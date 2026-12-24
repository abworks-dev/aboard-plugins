// Command ledgersign manages Ed25519 key generation, signing, and verification
// for release/plugins.json using only the Go standard library.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	transcriptDomain = "ABOARD-PLUGINS-LEDGER/v1"
	maxLedgerBytes   = 1 << 20
	maxSigBytes      = 16 << 10
)

var (
	keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,63}$`)
	hex64Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type rootKeyRecord struct {
	KeyID     string `json:"keyId"`
	Algorithm string `json:"algorithm"`
	PublicKey string `json:"publicKey"`
	Status    string `json:"status"`
	CreatedAt string `json:"createdAt"`
}

type rootKeysFile struct {
	Version int             `json:"version"`
	Keys    []rootKeyRecord `json:"keys"`
}

type privateKeyFile struct {
	Version    int    `json:"version"`
	KeyID      string `json:"keyId"`
	Algorithm  string `json:"algorithm"`
	PrivateKey string `json:"privateKey"`
	PublicKey  string `json:"publicKey"`
	CreatedAt  string `json:"createdAt"`
}

type ledgerSignature struct {
	Version       int    `json:"version"`
	Algorithm     string `json:"algorithm"`
	KeyID         string `json:"keyId"`
	Sequence      uint64 `json:"sequence"`
	SignedAt      string `json:"signedAt"`
	PayloadSHA256 string `json:"payloadSha256"`
	Signature     string `json:"signature"`
}

func signingTranscript(keyID string, sequence uint64, signedAt, payloadSHA256 string) []byte {
	return []byte(fmt.Sprintf("%s\nkeyId=%s\nsequence=%d\nsignedAt=%s\npayloadSha256=%s\n",
		transcriptDomain, keyID, sequence, signedAt, payloadSHA256))
}

func decodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}

func readBounded(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%s exceeds size limit or is not a regular file", path)
	}
	return os.ReadFile(path)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: ledgersign <keygen|sign|verify> [flags]")
	}
	switch args[0] {
	case "keygen":
		return runKeygen(args[1:], out)
	case "sign":
		return runSign(args[1:], out)
	case "verify":
		return runVerify(args[1:], out)
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func runKeygen(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	keyID := fs.String("key-id", "", "unique root key identifier")
	outPriv := fs.String("out-private", "", "output path for private key (outside git repo)")
	outPub := fs.String("out-public", "", "output path for public root-keys.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !keyIDPattern.MatchString(*keyID) || *outPriv == "" || *outPub == "" {
		return errors.New("keygen requires valid -key-id, -out-private, and -out-public")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	privB64 := base64.StdEncoding.EncodeToString(priv)

	if err := os.MkdirAll(filepath.Dir(*outPriv), 0700); err != nil {
		return err
	}
	privDoc := privateKeyFile{
		Version:    1,
		KeyID:      *keyID,
		Algorithm:  "ed25519",
		PrivateKey: privB64,
		PublicKey:  pubB64,
		CreatedAt:  now,
	}
	privBytes, err := json.MarshalIndent(privDoc, "", "  ")
	if err != nil {
		return err
	}
	privFile, err := os.OpenFile(*outPriv, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := privFile.Write(append(privBytes, '\n'))
	if err := errors.Join(writeErr, privFile.Close()); err != nil {
		_ = os.Remove(*outPriv)
		return err
	}

	var keysDoc rootKeysFile
	if existing, err := os.ReadFile(*outPub); err == nil {
		if err := decodeStrict(existing, &keysDoc); err != nil || keysDoc.Version != 1 {
			return fmt.Errorf("invalid existing public keys file: %w", err)
		}
		for _, k := range keysDoc.Keys {
			if k.KeyID == *keyID {
				return fmt.Errorf("keyId %q already exists in %s", *keyID, *outPub)
			}
		}
	} else {
		keysDoc.Version = 1
	}
	keysDoc.Keys = append(keysDoc.Keys, rootKeyRecord{
		KeyID:     *keyID,
		Algorithm: "ed25519",
		PublicKey: pubB64,
		Status:    "active",
		CreatedAt: now,
	})
	pubBytes, err := json.MarshalIndent(keysDoc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*outPub), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(*outPub, append(pubBytes, '\n'), 0644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "generated keyId=%s publicKey=%s\n", *keyID, pubB64)
	return err
}

func loadPrivateKey(filePath, envName string) (privateKeyFile, ed25519.PrivateKey, error) {
	var raw []byte
	var err error
	switch {
	case filePath != "" && envName != "":
		return privateKeyFile{}, nil, errors.New("specify only one of -private-key-file or -private-key-env")
	case filePath != "":
		raw, err = readBounded(filePath, 16<<10)
		if err != nil {
			return privateKeyFile{}, nil, err
		}
	case envName != "":
		val := strings.TrimSpace(os.Getenv(envName))
		if val == "" {
			return privateKeyFile{}, nil, fmt.Errorf("environment variable %s is empty", envName)
		}
		raw = []byte(val)
	default:
		return privateKeyFile{}, nil, errors.New("sign requires -private-key-file or -private-key-env")
	}
	var doc privateKeyFile
	if err := decodeStrict(raw, &doc); err != nil {
		return privateKeyFile{}, nil, fmt.Errorf("invalid private key JSON: %w", err)
	}
	if doc.Version != 1 || doc.Algorithm != "ed25519" || !keyIDPattern.MatchString(doc.KeyID) {
		return privateKeyFile{}, nil, errors.New("invalid private key metadata")
	}
	keyBytes, err := base64.StdEncoding.DecodeString(doc.PrivateKey)
	if err != nil || len(keyBytes) != ed25519.PrivateKeySize {
		return privateKeyFile{}, nil, errors.New("invalid Ed25519 private key length")
	}
	priv := ed25519.PrivateKey(keyBytes)
	expectedPub := base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
	if doc.PublicKey != "" && doc.PublicKey != expectedPub {
		return privateKeyFile{}, nil, errors.New("private key does not match declared publicKey")
	}
	return doc, priv, nil
}

func runSign(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	ledgerPath := fs.String("ledger", "", "path to release/plugins.json")
	outPath := fs.String("out", "", "output path for release/plugins.json.sig")
	keyIDFlag := fs.String("key-id", "", "optional keyId check")
	seqFlag := fs.Uint64("sequence", 0, "strictly monotonic ledger sequence (>= 1)")
	signedAtFlag := fs.String("signed-at", "", "optional RFC3339 UTC timestamp")
	privFile := fs.String("private-key-file", "", "path to private key JSON file")
	privEnv := fs.String("private-key-env", "", "environment variable containing private key JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *ledgerPath == "" || *outPath == "" || *seqFlag == 0 {
		return errors.New("sign requires -ledger, -out, and -sequence >= 1")
	}
	doc, priv, err := loadPrivateKey(*privFile, *privEnv)
	if err != nil {
		return err
	}
	if *keyIDFlag != "" && *keyIDFlag != doc.KeyID {
		return fmt.Errorf("keyId mismatch: flag=%s key=%s", *keyIDFlag, doc.KeyID)
	}
	rawLedger, err := readBounded(*ledgerPath, maxLedgerBytes)
	if err != nil {
		return err
	}
	var parsed map[string]any
	if err := decodeStrict(rawLedger, &parsed); err != nil {
		return fmt.Errorf("invalid ledger JSON: %w", err)
	}
	signedAt := *signedAtFlag
	if signedAt == "" {
		signedAt = time.Now().UTC().Format(time.RFC3339)
	} else if _, err := time.Parse(time.RFC3339, signedAt); err != nil {
		return fmt.Errorf("invalid -signed-at RFC3339 timestamp: %w", err)
	}
	sum := sha256.Sum256(rawLedger)
	payloadSHA := hex.EncodeToString(sum[:])
	transcript := signingTranscript(doc.KeyID, *seqFlag, signedAt, payloadSHA)
	sig := ed25519.Sign(priv, transcript)

	envelope := ledgerSignature{
		Version:       1,
		Algorithm:     "ed25519",
		KeyID:         doc.KeyID,
		Sequence:      *seqFlag,
		SignedAt:      signedAt,
		PayloadSHA256: payloadSHA,
		Signature:     base64.StdEncoding.EncodeToString(sig),
	}
	encoded, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*outPath, append(encoded, '\n'), 0644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "signed keyId=%s sequence=%d payloadSha256=%s\n", doc.KeyID, *seqFlag, payloadSHA)
	return err
}

func verifySignature(rawLedger, rawSig, rawKeys []byte, minSequence uint64) (ledgerSignature, error) {
	var keysDoc rootKeysFile
	if err := decodeStrict(rawKeys, &keysDoc); err != nil || keysDoc.Version != 1 || len(keysDoc.Keys) == 0 {
		return ledgerSignature{}, errors.New("invalid root-keys.json")
	}
	activeKeys := make(map[string]ed25519.PublicKey, len(keysDoc.Keys))
	for _, k := range keysDoc.Keys {
		if !keyIDPattern.MatchString(k.KeyID) || k.Algorithm != "ed25519" {
			return ledgerSignature{}, fmt.Errorf("invalid root key entry %q", k.KeyID)
		}
		if k.Status != "active" {
			continue
		}
		pubBytes, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err != nil || len(pubBytes) != ed25519.PublicKeySize {
			return ledgerSignature{}, fmt.Errorf("invalid Ed25519 public key for %q", k.KeyID)
		}
		activeKeys[k.KeyID] = ed25519.PublicKey(pubBytes)
	}
	var sig ledgerSignature
	if err := decodeStrict(rawSig, &sig); err != nil {
		return ledgerSignature{}, fmt.Errorf("invalid signature envelope: %w", err)
	}
	if sig.Version != 1 || sig.Algorithm != "ed25519" || !keyIDPattern.MatchString(sig.KeyID) ||
		sig.Sequence == 0 || sig.Sequence < minSequence || !hex64Pattern.MatchString(sig.PayloadSHA256) {
		return ledgerSignature{}, errors.New("invalid signature fields or sequence rollback")
	}
	if _, err := time.Parse(time.RFC3339, sig.SignedAt); err != nil {
		return ledgerSignature{}, errors.New("invalid signedAt timestamp")
	}
	pub, ok := activeKeys[sig.KeyID]
	if !ok {
		return ledgerSignature{}, fmt.Errorf("untrusted or inactive keyId %q", sig.KeyID)
	}
	sum := sha256.Sum256(rawLedger)
	if hex.EncodeToString(sum[:]) != sig.PayloadSHA256 {
		return ledgerSignature{}, errors.New("ledger payloadSha256 mismatch")
	}
	sigBytes, err := base64.StdEncoding.DecodeString(sig.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return ledgerSignature{}, errors.New("invalid Ed25519 signature encoding")
	}
	transcript := signingTranscript(sig.KeyID, sig.Sequence, sig.SignedAt, sig.PayloadSHA256)
	if !ed25519.Verify(pub, transcript, sigBytes) {
		return ledgerSignature{}, errors.New("Ed25519 signature verification failed")
	}
	return sig, nil
}

func runVerify(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	ledgerPath := fs.String("ledger", "", "path to release/plugins.json")
	sigPath := fs.String("sig", "", "path to release/plugins.json.sig")
	keysPath := fs.String("keys", "", "path to release/root-keys.json")
	minSeq := fs.Uint64("min-sequence", 1, "minimum accepted monotonic sequence")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *ledgerPath == "" || *sigPath == "" || *keysPath == "" {
		return errors.New("verify requires -ledger, -sig, and -keys")
	}
	rawLedger, err := readBounded(*ledgerPath, maxLedgerBytes)
	if err != nil {
		return err
	}
	rawSig, err := readBounded(*sigPath, maxSigBytes)
	if err != nil {
		return err
	}
	rawKeys, err := readBounded(*keysPath, maxSigBytes)
	if err != nil {
		return err
	}
	sig, err := verifySignature(rawLedger, rawSig, rawKeys, *minSeq)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "verified keyId=%s sequence=%d payloadSha256=%s\n", sig.KeyID, sig.Sequence, sig.PayloadSHA256)
	return err
}

// Keep strconv imported if needed for future extensions.
var _ = strconv.FormatUint

// Command ledgersign manages Ed25519 key generation, signing, and verification
// for release/plugins.json and individual Aboard plugin packages using only the
// Go standard library.
package main

import (
	"archive/zip"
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
	transcriptDomain             = "ABOARD-PLUGINS-LEDGER/v1"
	packageTranscriptDomain      = "ABOARD-PLUGIN-PACKAGE/v1"
	customMarketTranscriptDomain = "ABOARD-CUSTOM-MARKET/v1"
	domainOfficialLedger         = "official-ledger"
	domainCustomMarket           = "custom-market"
	maxLedgerBytes               = 1 << 20
	maxCustomMarketBytes         = 4 << 20
	maxManifestBytes             = 1 << 20
	maxPackageBytes              = 64 << 20
	maxSigBytes                  = 16 << 10
	defaultClockSkew             = time.Minute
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
	NotBefore string `json:"notBefore,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

type rootKeysFile struct {
	Version int             `json:"version"`
	Keys    []rootKeyRecord `json:"keys"`
}

type singlePublicKeyFile struct {
	Version   int    `json:"version,omitempty"`
	KeyID     string `json:"keyId"`
	Algorithm string `json:"algorithm"`
	PublicKey string `json:"publicKey"`
	Status    string `json:"status,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
	NotBefore string `json:"notBefore,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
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

// customMarketSignatureEnvelope matches aboard-host/internal/discovery/custommarket.detachedSigEnvelope
// verbatim (strict 4-field schema with DisallowUnknownFields).
type customMarketSignatureEnvelope struct {
	Version       int    `json:"version"`
	Algorithm     string `json:"algorithm"`
	PayloadSHA256 string `json:"payloadSha256"`
	Signature     string `json:"signature"`
}

// packageSignatureEnvelope matches aboard-host/internal/pluginplatform.PackageSignatureEnvelope
// verbatim so packages signed by ledgersign verify offline in Host.
type packageSignatureEnvelope struct {
	Version       int    `json:"version"`
	Algorithm     string `json:"algorithm"`
	KeyID         string `json:"keyId"`
	Sequence      uint64 `json:"sequence"`
	PackageID     string `json:"packageId"`
	PackageVer    string `json:"packageVersion"`
	Platform      string `json:"platform"`
	ArchiveSHA256 string `json:"archiveSha256"`
	WorkerSHA256  string `json:"workerSha256"`
	SignedAt      string `json:"signedAt"`
	NotBefore     string `json:"notBefore,omitempty"`
	ExpiresAt     string `json:"expiresAt,omitempty"`
	Signature     string `json:"signature"`
}

type packageManifestMeta struct {
	ID           string `json:"id"`
	Version      string `json:"version"`
	Platform     string `json:"platform"`
	WorkerSHA256 string `json:"workerSha256"`
}

func signingTranscript(keyID string, sequence uint64, signedAt, payloadSHA256 string) []byte {
	return []byte(fmt.Sprintf("%s\nkeyId=%s\nsequence=%d\nsignedAt=%s\npayloadSha256=%s\n",
		transcriptDomain, keyID, sequence, signedAt, payloadSHA256))
}

// customMarketSigningTranscript reproduces aboard-host/internal/discovery/custommarket.customMarketTranscript
// byte-for-byte ("ABOARD-CUSTOM-MARKET/v1\npayloadSha256=<64-hex>\n").
func customMarketSigningTranscript(payloadSHA256 string) []byte {
	return []byte(customMarketTranscriptDomain + "\npayloadSha256=" + payloadSHA256 + "\n")
}

// packageSigningTranscript reproduces aboard-host/internal/pluginplatform.PackageSigningTranscript
// byte-for-byte.
func packageSigningTranscript(env packageSignatureEnvelope) []byte {
	return []byte(fmt.Sprintf("%s\nkeyId=%s\nsequence=%d\npackageId=%s\npackageVersion=%s\nplatform=%s\narchiveSha256=%s\nworkerSha256=%s\nsignedAt=%s\nnotBefore=%s\nexpiresAt=%s\n",
		packageTranscriptDomain,
		env.KeyID, env.Sequence, env.PackageID, env.PackageVer, env.Platform,
		env.ArchiveSHA256, env.WorkerSHA256, env.SignedAt, env.NotBefore, env.ExpiresAt))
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
		return errors.New("usage: ledgersign <keygen|sign|verify|sign-package|verify-package> [flags]")
	}
	switch args[0] {
	case "keygen":
		return runKeygen(args[1:], out)
	case "sign":
		return runSign(args[1:], out)
	case "verify":
		return runVerify(args[1:], out)
	case "sign-package":
		return runSignPackage(args[1:], out)
	case "verify-package":
		return runVerifyPackage(args[1:], out)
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

func loadCustomMarketPrivateKey(filePath, envName string) (string, ed25519.PrivateKey, error) {
	var raw []byte
	var err error
	switch {
	case filePath != "" && envName != "":
		return "", nil, errors.New("specify only one of -private-key-file or -private-key-env")
	case filePath != "":
		raw, err = readBounded(filePath, 16<<10)
		if err != nil {
			return "", nil, err
		}
	case envName != "":
		val := strings.TrimSpace(os.Getenv(envName))
		if val == "" {
			return "", nil, fmt.Errorf("environment variable %s is empty", envName)
		}
		raw = []byte(val)
	default:
		return "", nil, errors.New("sign requires -private-key-file or -private-key-env")
	}
	defer clear(raw)

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var doc privateKeyFile
		if err := decodeStrict(trimmed, &doc); err != nil {
			return "", nil, fmt.Errorf("invalid private key JSON: %w", err)
		}
		if doc.Version != 1 || doc.Algorithm != "ed25519" || !keyIDPattern.MatchString(doc.KeyID) {
			return "", nil, errors.New("invalid private key metadata")
		}
		keyBytes, err := base64.StdEncoding.DecodeString(doc.PrivateKey)
		if err != nil || len(keyBytes) != ed25519.PrivateKeySize {
			return "", nil, errors.New("invalid Ed25519 private key length")
		}
		priv := ed25519.PrivateKey(keyBytes)
		expectedPub := base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
		if doc.PublicKey != "" && doc.PublicKey != expectedPub {
			clear(priv)
			return "", nil, errors.New("private key does not match declared publicKey")
		}
		return doc.KeyID, priv, nil
	}

	// Support raw base64-encoded 32-byte Ed25519 seed (sealed by Host bootstrap-market)
	// or raw base64-encoded 64-byte Ed25519 private key.
	decoded, err := base64.StdEncoding.DecodeString(string(trimmed))
	if err != nil {
		return "", nil, errors.New("invalid Ed25519 private key encoding (expected JSON privateKeyFile or base64 32-byte seed / 64-byte private key)")
	}
	defer clear(decoded)
	switch len(decoded) {
	case ed25519.SeedSize:
		return "raw-seed", ed25519.NewKeyFromSeed(decoded), nil
	case ed25519.PrivateKeySize:
		priv := make(ed25519.PrivateKey, ed25519.PrivateKeySize)
		copy(priv, decoded)
		return "raw-key", priv, nil
	default:
		return "", nil, fmt.Errorf("invalid raw Ed25519 key length %d (expected 32-byte seed or 64-byte private key)", len(decoded))
	}
}

func runSign(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	domainFlag := fs.String("domain", domainOfficialLedger, "signature transcript domain (official-ledger or custom-market)")
	ledgerPath := fs.String("ledger", "", "path to release/plugins.json or custom market.json")
	marketPath := fs.String("market", "", "alias for -ledger when -domain custom-market")
	outPath := fs.String("out", "", "output path for detached .sig JSON")
	keyIDFlag := fs.String("key-id", "", "optional keyId check")
	seqFlag := fs.Uint64("sequence", 0, "strictly monotonic ledger sequence (>= 1, required for official-ledger)")
	signedAtFlag := fs.String("signed-at", "", "optional RFC3339 UTC timestamp (official-ledger)")
	privFile := fs.String("private-key-file", "", "path to private key JSON file")
	privEnv := fs.String("private-key-env", "", "environment variable containing private key JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	targetPath := *ledgerPath
	if targetPath == "" {
		targetPath = *marketPath
	} else if *marketPath != "" && *marketPath != targetPath {
		return errors.New("specify only one of -ledger or -market")
	}

	switch *domainFlag {
	case domainOfficialLedger:
		if targetPath == "" || *outPath == "" || *seqFlag == 0 {
			return errors.New("sign requires -ledger, -out, and -sequence >= 1")
		}
		doc, priv, err := loadPrivateKey(*privFile, *privEnv)
		if err != nil {
			return err
		}
		if *keyIDFlag != "" && *keyIDFlag != doc.KeyID {
			return fmt.Errorf("keyId mismatch: flag=%s key=%s", *keyIDFlag, doc.KeyID)
		}
		rawLedger, err := readBounded(targetPath, maxLedgerBytes)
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

	case domainCustomMarket:
		if targetPath == "" || *outPath == "" {
			return errors.New("sign -domain custom-market requires -ledger (or -market) and -out")
		}
		keyLabel, priv, err := loadCustomMarketPrivateKey(*privFile, *privEnv)
		if err != nil {
			return err
		}
		defer clear(priv)
		if *keyIDFlag != "" && keyLabel != "raw-seed" && keyLabel != "raw-key" && *keyIDFlag != keyLabel {
			return fmt.Errorf("keyId mismatch: flag=%s key=%s", *keyIDFlag, keyLabel)
		}
		rawCatalog, err := readBounded(targetPath, maxCustomMarketBytes)
		if err != nil {
			return err
		}
		var parsed map[string]any
		if err := decodeStrict(rawCatalog, &parsed); err != nil {
			return fmt.Errorf("invalid custom market JSON: %w", err)
		}
		sum := sha256.Sum256(rawCatalog)
		payloadSHA := hex.EncodeToString(sum[:])
		sig := ed25519.Sign(priv, customMarketSigningTranscript(payloadSHA))

		envelope := customMarketSignatureEnvelope{
			Version:       1,
			Algorithm:     "ed25519",
			PayloadSHA256: payloadSHA,
			Signature:     base64.StdEncoding.EncodeToString(sig),
		}
		encoded, err := json.MarshalIndent(envelope, "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(*outPath), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(*outPath, append(encoded, '\n'), 0644); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "signed-custom-market keyId=%s payloadSha256=%s\n", keyLabel, payloadSHA)
		return err

	default:
		return fmt.Errorf("unsupported -domain %q (expected %q or %q)", *domainFlag, domainOfficialLedger, domainCustomMarket)
	}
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

func verifyCustomMarketSignature(rawCatalog, rawSig []byte, pubKeys []ed25519.PublicKey) (customMarketSignatureEnvelope, error) {
	if len(rawCatalog) == 0 || len(rawCatalog) > maxCustomMarketBytes || len(rawSig) == 0 || len(pubKeys) == 0 {
		return customMarketSignatureEnvelope{}, errors.New("invalid custom market signature verification input")
	}
	var env customMarketSignatureEnvelope
	if err := decodeStrict(bytes.TrimSpace(rawSig), &env); err != nil {
		return customMarketSignatureEnvelope{}, fmt.Errorf("invalid custom market signature envelope: %w", err)
	}
	if env.Version != 1 || env.Algorithm != "ed25519" || !hex64Pattern.MatchString(env.PayloadSHA256) {
		return customMarketSignatureEnvelope{}, errors.New("invalid custom market signature envelope fields")
	}
	sum := sha256.Sum256(rawCatalog)
	gotSHA := hex.EncodeToString(sum[:])
	if gotSHA != env.PayloadSHA256 {
		return customMarketSignatureEnvelope{}, errors.New("custom market payloadSha256 mismatch")
	}
	sigBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(env.Signature))
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return customMarketSignatureEnvelope{}, errors.New("invalid Ed25519 signature encoding")
	}
	transcript := customMarketSigningTranscript(gotSHA)
	for _, pub := range pubKeys {
		if len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, transcript, sigBytes) {
			return env, nil
		}
	}
	return customMarketSignatureEnvelope{}, errors.New("Ed25519 custom market signature verification failed")
}

func runVerify(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	domainFlag := fs.String("domain", domainOfficialLedger, "signature transcript domain (official-ledger or custom-market)")
	ledgerPath := fs.String("ledger", "", "path to release/plugins.json or custom market.json")
	marketPath := fs.String("market", "", "alias for -ledger when -domain custom-market")
	sigPath := fs.String("sig", "", "path to detached .sig JSON")
	keysPath := fs.String("keys", "", "path to public keys JSON ({keys:[...]} or single public key object)")
	pubKeyB64 := fs.String("pub-key", "", "raw base64 32-byte Ed25519 public key (for -domain custom-market)")
	minSeq := fs.Uint64("min-sequence", 1, "minimum accepted monotonic sequence (official-ledger)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	targetPath := *ledgerPath
	if targetPath == "" {
		targetPath = *marketPath
	} else if *marketPath != "" && *marketPath != targetPath {
		return errors.New("specify only one of -ledger or -market")
	}

	switch *domainFlag {
	case domainOfficialLedger:
		if targetPath == "" || *sigPath == "" || *keysPath == "" {
			return errors.New("verify requires -ledger, -sig, and -keys")
		}
		rawLedger, err := readBounded(targetPath, maxLedgerBytes)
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

	case domainCustomMarket:
		if targetPath == "" || *sigPath == "" {
			return errors.New("verify -domain custom-market requires -ledger (or -market) and -sig")
		}
		if (*keysPath == "") == (strings.TrimSpace(*pubKeyB64) == "") {
			return errors.New("verify -domain custom-market requires exactly one of -keys or -pub-key")
		}
		rawCatalog, err := readBounded(targetPath, maxCustomMarketBytes)
		if err != nil {
			return err
		}
		rawSig, err := readBounded(*sigPath, maxSigBytes)
		if err != nil {
			return err
		}
		var pubs []ed25519.PublicKey
		if strings.TrimSpace(*pubKeyB64) != "" {
			rawPub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(*pubKeyB64))
			if err != nil || len(rawPub) != ed25519.PublicKeySize {
				return errors.New("invalid -pub-key base64 Ed25519 public key")
			}
			pubs = []ed25519.PublicKey{ed25519.PublicKey(rawPub)}
		} else {
			rawKeys, err := readBounded(*keysPath, maxSigBytes)
			if err != nil {
				return err
			}
			records, err := parsePublicKeyRecords(rawKeys)
			if err != nil {
				return err
			}
			for _, rec := range records {
				if rec.Status != "active" {
					continue
				}
				rawPub, err := base64.StdEncoding.DecodeString(rec.PublicKey)
				if err == nil && len(rawPub) == ed25519.PublicKeySize {
					pubs = append(pubs, ed25519.PublicKey(rawPub))
				}
			}
		}
		env, err := verifyCustomMarketSignature(rawCatalog, rawSig, pubs)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "verified-custom-market payloadSha256=%s\n", env.PayloadSHA256)
		return err

	default:
		return fmt.Errorf("unsupported -domain %q (expected %q or %q)", *domainFlag, domainOfficialLedger, domainCustomMarket)
	}
}

func workerEntryForPlatform(platform string) (string, error) {
	switch platform {
	case "windows-amd64":
		return "worker.exe", nil
	case "linux-amd64", "linux-arm64", "darwin-arm64", "darwin-amd64":
		return "worker", nil
	default:
		return "", fmt.Errorf("unsupported package platform %q", platform)
	}
}

func inspectPackageArchiveBytes(rawZip []byte) (packageManifestMeta, string, error) {
	if len(rawZip) == 0 || len(rawZip) > maxPackageBytes {
		return packageManifestMeta{}, "", errors.New("package archive is empty or exceeds 64 MiB limit")
	}
	archiveSum := sha256.Sum256(rawZip)
	archiveSHA := hex.EncodeToString(archiveSum[:])

	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		return packageManifestMeta{}, "", fmt.Errorf("open plugin archive: %w", err)
	}

	var manifestFile *zip.File
	filesByName := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		if _, dup := filesByName[f.Name]; dup {
			return packageManifestMeta{}, "", fmt.Errorf("duplicate archive entry %q", f.Name)
		}
		filesByName[f.Name] = f
		if f.Name == "manifest.json" {
			manifestFile = f
		}
	}
	if manifestFile == nil {
		return packageManifestMeta{}, "", errors.New("package archive is missing manifest.json")
	}
	rc, err := manifestFile.Open()
	if err != nil {
		return packageManifestMeta{}, "", fmt.Errorf("read manifest.json: %w", err)
	}
	manifestRaw, readErr := io.ReadAll(io.LimitReader(rc, maxManifestBytes+1))
	closeErr := rc.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return packageManifestMeta{}, "", fmt.Errorf("read manifest.json: %w", err)
	}
	if len(manifestRaw) == 0 || len(manifestRaw) > maxManifestBytes {
		return packageManifestMeta{}, "", errors.New("manifest.json is empty or exceeds 1 MiB limit")
	}

	var meta packageManifestMeta
	if err := json.Unmarshal(manifestRaw, &meta); err != nil {
		return packageManifestMeta{}, "", fmt.Errorf("decode manifest.json: %w", err)
	}
	if strings.TrimSpace(meta.ID) == "" || strings.TrimSpace(meta.Version) == "" ||
		!hex64Pattern.MatchString(meta.WorkerSHA256) {
		return packageManifestMeta{}, "", errors.New("manifest.json missing id, version, or valid workerSha256")
	}
	workerName, err := workerEntryForPlatform(meta.Platform)
	if err != nil {
		return packageManifestMeta{}, "", err
	}
	workerFile, ok := filesByName[workerName]
	if !ok {
		return packageManifestMeta{}, "", fmt.Errorf("package archive missing %s", workerName)
	}
	wrc, err := workerFile.Open()
	if err != nil {
		return packageManifestMeta{}, "", fmt.Errorf("read %s: %w", workerName, err)
	}
	hasher := sha256.New()
	n, copyErr := io.Copy(hasher, io.LimitReader(wrc, maxPackageBytes+1))
	wCloseErr := wrc.Close()
	if err := errors.Join(copyErr, wCloseErr); err != nil {
		return packageManifestMeta{}, "", fmt.Errorf("hash %s: %w", workerName, err)
	}
	if n == 0 || n > maxPackageBytes {
		return packageManifestMeta{}, "", fmt.Errorf("%s is empty or exceeds 64 MiB limit", workerName)
	}
	actualWorkerSHA := hex.EncodeToString(hasher.Sum(nil))
	if actualWorkerSHA != meta.WorkerSHA256 {
		return packageManifestMeta{}, "", fmt.Errorf("manifest workerSha256 mismatch: manifest=%s actual=%s", meta.WorkerSHA256, actualWorkerSHA)
	}
	return meta, archiveSHA, nil
}

func parsePublicKeyRecords(rawKeys []byte) ([]rootKeyRecord, error) {
	var records []rootKeyRecord
	var keysDoc rootKeysFile
	if err := decodeStrict(rawKeys, &keysDoc); err == nil && (keysDoc.Version == 0 || keysDoc.Version == 1) && len(keysDoc.Keys) > 0 {
		records = keysDoc.Keys
	} else {
		var single singlePublicKeyFile
		if err2 := decodeStrict(rawKeys, &single); err2 != nil {
			return nil, errors.New("invalid public keys JSON (expected {keys:[...]} or single public key object)")
		}
		if single.Version != 0 && single.Version != 1 {
			return nil, errors.New("unsupported public key document version")
		}
		status := single.Status
		if status == "" {
			status = "active"
		}
		records = []rootKeyRecord{{
			KeyID:     single.KeyID,
			Algorithm: single.Algorithm,
			PublicKey: single.PublicKey,
			Status:    status,
			CreatedAt: single.CreatedAt,
			NotBefore: single.NotBefore,
			ExpiresAt: single.ExpiresAt,
		}}
	}

	seen := make(map[string]bool, len(records))
	for _, k := range records {
		if !keyIDPattern.MatchString(k.KeyID) || k.Algorithm != "ed25519" || seen[k.KeyID] {
			return nil, fmt.Errorf("invalid or duplicate public key entry %q", k.KeyID)
		}
		switch k.Status {
		case "active", "retired", "revoked":
		default:
			return nil, fmt.Errorf("invalid public key status %q for %q", k.Status, k.KeyID)
		}
		pubBytes, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err != nil || len(pubBytes) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("invalid Ed25519 public key for %q", k.KeyID)
		}
		if k.CreatedAt != "" {
			if _, err := time.Parse(time.RFC3339, k.CreatedAt); err != nil {
				return nil, fmt.Errorf("invalid createdAt for key %q", k.KeyID)
			}
		}
		if k.NotBefore != "" {
			if _, err := time.Parse(time.RFC3339, k.NotBefore); err != nil {
				return nil, fmt.Errorf("invalid notBefore for key %q", k.KeyID)
			}
		}
		if k.ExpiresAt != "" {
			if _, err := time.Parse(time.RFC3339, k.ExpiresAt); err != nil {
				return nil, fmt.Errorf("invalid expiresAt for key %q", k.KeyID)
			}
		}
		seen[k.KeyID] = true
	}
	return records, nil
}

func resolveActiveKey(records []rootKeyRecord, keyID string, now time.Time, skew time.Duration) (ed25519.PublicKey, error) {
	if !keyIDPattern.MatchString(keyID) {
		return nil, fmt.Errorf("invalid keyId %q", keyID)
	}
	if skew < 0 {
		skew = 0
	}
	nowUTC := now.UTC()
	for _, k := range records {
		if k.KeyID != keyID {
			continue
		}
		if k.Status != "active" {
			return nil, fmt.Errorf("key %q has non-active status %q", keyID, k.Status)
		}
		if k.NotBefore != "" {
			nb, err := time.Parse(time.RFC3339, k.NotBefore)
			if err != nil {
				return nil, fmt.Errorf("invalid notBefore for key %q", keyID)
			}
			if nowUTC.Add(skew).Before(nb.UTC()) {
				return nil, fmt.Errorf("key %q not valid before %s", keyID, k.NotBefore)
			}
		}
		if k.ExpiresAt != "" {
			exp, err := time.Parse(time.RFC3339, k.ExpiresAt)
			if err != nil {
				return nil, fmt.Errorf("invalid expiresAt for key %q", keyID)
			}
			if !nowUTC.Before(exp.UTC()) {
				return nil, fmt.Errorf("key %q expired at %s", keyID, k.ExpiresAt)
			}
		}
		pubBytes, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err != nil || len(pubBytes) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("invalid Ed25519 public key for %q", keyID)
		}
		return ed25519.PublicKey(pubBytes), nil
	}
	return nil, fmt.Errorf("untrusted keyId %q", keyID)
}

func checkPackageWindow(signedAtRaw, notBeforeRaw, expiresAtRaw string, now time.Time, skew time.Duration) error {
	signedAt, err := time.Parse(time.RFC3339, signedAtRaw)
	if err != nil {
		return errors.New("invalid signedAt RFC3339 timestamp")
	}
	if skew < 0 {
		skew = 0
	}
	nowUTC := now.UTC()
	if signedAt.UTC().After(nowUTC.Add(skew)) {
		return fmt.Errorf("signature signedAt %s is in the future", signedAtRaw)
	}
	if notBeforeRaw != "" {
		nb, err := time.Parse(time.RFC3339, notBeforeRaw)
		if err != nil {
			return errors.New("invalid notBefore RFC3339 timestamp")
		}
		if nowUTC.Add(skew).Before(nb.UTC()) {
			return fmt.Errorf("signature not valid before %s", notBeforeRaw)
		}
	}
	if expiresAtRaw != "" {
		exp, err := time.Parse(time.RFC3339, expiresAtRaw)
		if err != nil {
			return errors.New("invalid expiresAt RFC3339 timestamp")
		}
		if !nowUTC.Before(exp.UTC()) {
			return fmt.Errorf("signature expired at %s", expiresAtRaw)
		}
	}
	return nil
}

func runSignPackage(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sign-package", flag.ContinueOnError)
	pkgPath := fs.String("package", "", "path to packed plugin .zip archive")
	outPath := fs.String("out", "", "output path for package signature JSON")
	seqFlag := fs.Uint64("sequence", 0, "strictly monotonic package signature sequence (>= 1)")
	keyIDFlag := fs.String("key-id", "", "optional keyId override")
	privFile := fs.String("private-key-file", "", "path to private key JSON file")
	privEnv := fs.String("private-key-env", "", "environment variable containing private key JSON")
	signedAtFlag := fs.String("signed-at", "", "optional RFC3339 UTC timestamp")
	notBeforeFlag := fs.String("not-before", "", "optional RFC3339 notBefore timestamp")
	expiresAtFlag := fs.String("expires-at", "", "optional RFC3339 expiresAt timestamp")
	ttlHours := fs.Int("ttl-hours", 0, "optional validity duration in hours from signedAt (mutually exclusive with -expires-at)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pkgPath == "" || *outPath == "" || *seqFlag == 0 {
		return errors.New("sign-package requires -package, -out, and -sequence >= 1")
	}
	if *ttlHours < 0 {
		return errors.New("-ttl-hours must be >= 0")
	}
	if *ttlHours > 0 && *expiresAtFlag != "" {
		return errors.New("-ttl-hours and -expires-at are mutually exclusive")
	}

	doc, priv, err := loadPrivateKey(*privFile, *privEnv)
	if err != nil {
		return err
	}
	effectiveKeyID := doc.KeyID
	if *keyIDFlag != "" {
		if !keyIDPattern.MatchString(*keyIDFlag) {
			return fmt.Errorf("invalid -key-id %q", *keyIDFlag)
		}
		effectiveKeyID = *keyIDFlag
	}

	rawZip, err := readBounded(*pkgPath, maxPackageBytes)
	if err != nil {
		return err
	}
	meta, archiveSHA, err := inspectPackageArchiveBytes(rawZip)
	if err != nil {
		return err
	}

	var signedAtTime time.Time
	signedAt := *signedAtFlag
	if signedAt == "" {
		signedAtTime = time.Now().UTC().Truncate(time.Second)
		signedAt = signedAtTime.Format(time.RFC3339)
	} else {
		parsed, err := time.Parse(time.RFC3339, signedAt)
		if err != nil {
			return fmt.Errorf("invalid -signed-at RFC3339 timestamp: %w", err)
		}
		signedAtTime = parsed.UTC()
	}

	var nbTime time.Time
	notBefore := *notBeforeFlag
	if notBefore != "" {
		parsed, err := time.Parse(time.RFC3339, notBefore)
		if err != nil {
			return fmt.Errorf("invalid -not-before RFC3339 timestamp: %w", err)
		}
		nbTime = parsed.UTC()
	}

	expiresAt := *expiresAtFlag
	if *ttlHours > 0 {
		expiresAt = signedAtTime.Add(time.Duration(*ttlHours) * time.Hour).UTC().Format(time.RFC3339)
	}
	if expiresAt != "" {
		expTime, err := time.Parse(time.RFC3339, expiresAt)
		if err != nil {
			return fmt.Errorf("invalid -expires-at RFC3339 timestamp: %w", err)
		}
		if notBefore != "" && !expTime.UTC().After(nbTime) {
			return errors.New("-expires-at must be after -not-before")
		}
	}

	env := packageSignatureEnvelope{
		Version:       1,
		Algorithm:     "ed25519",
		KeyID:         effectiveKeyID,
		Sequence:      *seqFlag,
		PackageID:     meta.ID,
		PackageVer:    meta.Version,
		Platform:      meta.Platform,
		ArchiveSHA256: archiveSHA,
		WorkerSHA256:  meta.WorkerSHA256,
		SignedAt:      signedAt,
		NotBefore:     notBefore,
		ExpiresAt:     expiresAt,
	}
	sig := ed25519.Sign(priv, packageSigningTranscript(env))
	env.Signature = base64.StdEncoding.EncodeToString(sig)

	encoded, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*outPath), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(*outPath, append(encoded, '\n'), 0644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(
		out,
		"signed-package keyId=%s sequence=%d packageId=%s packageVersion=%s platform=%s archiveSha256=%s workerSha256=%s\n",
		env.KeyID, env.Sequence, env.PackageID, env.PackageVer, env.Platform, env.ArchiveSHA256, env.WorkerSHA256,
	)
	return err
}

func verifyPackageSignature(rawZip, rawSig, rawKeys []byte, minSequence uint64, now time.Time, skew time.Duration) (packageSignatureEnvelope, error) {
	records, err := parsePublicKeyRecords(rawKeys)
	if err != nil {
		return packageSignatureEnvelope{}, err
	}
	var env packageSignatureEnvelope
	if err := decodeStrict(rawSig, &env); err != nil {
		return packageSignatureEnvelope{}, fmt.Errorf("invalid package signature envelope: %w", err)
	}
	if env.Version != 1 || env.Algorithm != "ed25519" ||
		!hex64Pattern.MatchString(env.ArchiveSHA256) || !hex64Pattern.MatchString(env.WorkerSHA256) {
		return packageSignatureEnvelope{}, errors.New("invalid package signature envelope fields")
	}
	if minSequence == 0 {
		minSequence = 1
	}
	if env.Sequence == 0 || env.Sequence < minSequence {
		return packageSignatureEnvelope{}, fmt.Errorf("package signature sequence %d is below minimum %d", env.Sequence, minSequence)
	}
	meta, archiveSHA, err := inspectPackageArchiveBytes(rawZip)
	if err != nil {
		return packageSignatureEnvelope{}, err
	}
	if env.ArchiveSHA256 != archiveSHA {
		return packageSignatureEnvelope{}, errors.New("package archiveSha256 mismatch")
	}
	if env.PackageID != meta.ID || env.PackageVer != meta.Version || env.Platform != meta.Platform {
		return packageSignatureEnvelope{}, errors.New("package attestation identity mismatch")
	}
	if env.WorkerSHA256 != meta.WorkerSHA256 {
		return packageSignatureEnvelope{}, errors.New("package attestation workerSha256 mismatch")
	}
	pub, err := resolveActiveKey(records, env.KeyID, now, skew)
	if err != nil {
		return packageSignatureEnvelope{}, err
	}
	if err := checkPackageWindow(env.SignedAt, env.NotBefore, env.ExpiresAt, now, skew); err != nil {
		return packageSignatureEnvelope{}, err
	}
	sigBytes, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return packageSignatureEnvelope{}, errors.New("invalid Ed25519 signature encoding")
	}
	if !ed25519.Verify(pub, packageSigningTranscript(env), sigBytes) {
		return packageSignatureEnvelope{}, errors.New("Ed25519 package signature verification failed")
	}
	return env, nil
}

func runVerifyPackage(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("verify-package", flag.ContinueOnError)
	pkgPath := fs.String("package", "", "path to packed plugin .zip archive")
	sigPath := fs.String("sig", "", "path to package signature JSON")
	keysPath := fs.String("keys", "", "path to public keys JSON ({keys:[...]} or single public key object)")
	minSeq := fs.Uint64("min-sequence", 1, "minimum accepted monotonic sequence")
	nowFlag := fs.String("now", "", "optional RFC3339 verification timestamp (defaults to UTC now)")
	skewFlag := fs.Duration("clock-skew", defaultClockSkew, "allowed clock skew for signedAt and notBefore")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pkgPath == "" || *sigPath == "" || *keysPath == "" {
		return errors.New("verify-package requires -package, -sig, and -keys")
	}
	now := time.Now().UTC()
	if *nowFlag != "" {
		parsed, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return fmt.Errorf("invalid -now RFC3339 timestamp: %w", err)
		}
		now = parsed.UTC()
	}
	rawZip, err := readBounded(*pkgPath, maxPackageBytes)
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
	env, err := verifyPackageSignature(rawZip, rawSig, rawKeys, *minSeq, now, *skewFlag)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(
		out,
		"verified-package keyId=%s sequence=%d packageId=%s packageVersion=%s platform=%s archiveSha256=%s workerSha256=%s\n",
		env.KeyID, env.Sequence, env.PackageID, env.PackageVer, env.Platform, env.ArchiveSHA256, env.WorkerSHA256,
	)
	return err
}

// Keep strconv imported if needed for future extensions.
var _ = strconv.FormatUint

package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTestPluginZip(t *testing.T, zipPath string, manifest map[string]any, workerName string, workerBytes []byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	mw, err := zw.Create("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		t.Fatal(err)
	}
	ww, err := zw.Create(workerName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ww.Write(workerBytes); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zipPath, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestLedgerSignAndVerify(t *testing.T) {
	dir := t.TempDir()
	privPath := filepath.Join(dir, "private.key.json")
	pubPath := filepath.Join(dir, "root-keys.json")
	ledgerPath := filepath.Join(dir, "plugins.json")
	sigPath := filepath.Join(dir, "plugins.json.sig")

	if err := os.WriteFile(ledgerPath, []byte("{\"version\":1,\"packages\":[]}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"keygen", "-key-id", "aboard-test-root-v1", "-out-private", privPath, "-out-public", pubPath}, &out); err != nil {
		t.Fatalf("keygen: %v", err)
	}
	out.Reset()
	if err := run([]string{"sign", "-ledger", ledgerPath, "-out", sigPath, "-sequence", "2", "-private-key-file", privPath}, &out); err != nil {
		t.Fatalf("sign: %v", err)
	}
	out.Reset()
	if err := run([]string{"verify", "-ledger", ledgerPath, "-sig", sigPath, "-keys", pubPath, "-min-sequence", "2"}, &out); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !strings.Contains(out.String(), "verified keyId=aboard-test-root-v1 sequence=2") {
		t.Fatalf("unexpected verify output: %s", out.String())
	}
	// Anti-rollback check: require sequence >= 3 must fail.
	if err := run([]string{"verify", "-ledger", ledgerPath, "-sig", sigPath, "-keys", pubPath, "-min-sequence", "3"}, &out); err == nil {
		t.Fatal("accepted rolled-back sequence")
	}
	// Tampered ledger must fail.
	if err := os.WriteFile(ledgerPath, []byte("{\"version\":1,\"packages\":[],\"yanked\":[]}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"verify", "-ledger", ledgerPath, "-sig", sigPath, "-keys", pubPath, "-min-sequence", "1"}, &out); err == nil {
		t.Fatal("accepted tampered ledger")
	}
	// Restore ledger, revoke key in root-keys.json -> must fail.
	if err := os.WriteFile(ledgerPath, []byte("{\"version\":1,\"packages\":[]}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	rawPub, _ := os.ReadFile(pubPath)
	var keys rootKeysFile
	_ = json.Unmarshal(rawPub, &keys)
	keys.Keys[0].Status = "revoked"
	revokedBytes, _ := json.Marshal(keys)
	_ = os.WriteFile(pubPath, revokedBytes, 0644)
	if err := run([]string{"verify", "-ledger", ledgerPath, "-sig", sigPath, "-keys", pubPath, "-min-sequence", "1"}, &out); err == nil {
		t.Fatal("accepted revoked key")
	}
}

func TestPackageTranscriptExactParity(t *testing.T) {
	env := packageSignatureEnvelope{
		Version:       1,
		Algorithm:     "ed25519",
		KeyID:         "acme-local-2026-v1",
		Sequence:      7,
		PackageID:     "acme.postiz.connector",
		PackageVer:    "1.2.3",
		Platform:      "windows-amd64",
		ArchiveSHA256: strings.Repeat("a", 64),
		WorkerSHA256:  strings.Repeat("b", 64),
		SignedAt:      "2026-12-30T12:00:00Z",
		NotBefore:     "2026-12-30T11:55:00Z",
		ExpiresAt:     "2027-01-30T12:00:00Z",
	}
	want := "ABOARD-PLUGIN-PACKAGE/v1\n" +
		"keyId=acme-local-2026-v1\n" +
		"sequence=7\n" +
		"packageId=acme.postiz.connector\n" +
		"packageVersion=1.2.3\n" +
		"platform=windows-amd64\n" +
		"archiveSha256=" + strings.Repeat("a", 64) + "\n" +
		"workerSha256=" + strings.Repeat("b", 64) + "\n" +
		"signedAt=2026-12-30T12:00:00Z\n" +
		"notBefore=2026-12-30T11:55:00Z\n" +
		"expiresAt=2027-01-30T12:00:00Z\n"
	if got := string(packageSigningTranscript(env)); got != want {
		t.Fatalf("package transcript mismatch:\ngot:\n%q\nwant:\n%q", got, want)
	}

	env.NotBefore = ""
	env.ExpiresAt = ""
	wantEmptyBounds := "ABOARD-PLUGIN-PACKAGE/v1\n" +
		"keyId=acme-local-2026-v1\n" +
		"sequence=7\n" +
		"packageId=acme.postiz.connector\n" +
		"packageVersion=1.2.3\n" +
		"platform=windows-amd64\n" +
		"archiveSha256=" + strings.Repeat("a", 64) + "\n" +
		"workerSha256=" + strings.Repeat("b", 64) + "\n" +
		"signedAt=2026-12-30T12:00:00Z\n" +
		"notBefore=\n" +
		"expiresAt=\n"
	if got := string(packageSigningTranscript(env)); got != wantEmptyBounds {
		t.Fatalf("package transcript (empty bounds) mismatch:\ngot:\n%q\nwant:\n%q", got, wantEmptyBounds)
	}
}

func TestPackageSignAndVerifyLifecycle(t *testing.T) {
	dir := t.TempDir()
	privPath := filepath.Join(dir, "local-priv.json")
	pubPath := filepath.Join(dir, "local-pub.json")
	singlePubPath := filepath.Join(dir, "single-pub.json")
	pkgPath := filepath.Join(dir, "acme.postiz-0.1.0-windows-amd64.zip")
	sigPath := filepath.Join(dir, "acme.postiz-0.1.0-windows-amd64.zip.sig.json")

	workerBytes := []byte("synthetic-worker-binary-payload-v1")
	workerSHA := sha256Hex(workerBytes)
	baseManifest := map[string]any{
		"format":       "aboard.plugin.v2",
		"id":           "acme.postiz",
		"version":      "0.1.0",
		"publisher":    "acme",
		"platform":     "windows-amd64",
		"workerSha256": workerSHA,
	}
	writeTestPluginZip(t, pkgPath, baseManifest, "worker.exe", workerBytes)

	var out bytes.Buffer
	if err := run([]string{"keygen", "-key-id", "acme-local-v1", "-out-private", privPath, "-out-public", pubPath}, &out); err != nil {
		t.Fatalf("keygen: %v", err)
	}

	// Also build a single public key JSON object file to verify both -keys shapes.
	rawKeys, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	var keysDoc rootKeysFile
	if err := json.Unmarshal(rawKeys, &keysDoc); err != nil || len(keysDoc.Keys) != 1 {
		t.Fatalf("unexpected pub keys doc: %v", err)
	}
	singleBytes, err := json.MarshalIndent(keysDoc.Keys[0], "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(singlePubPath, singleBytes, 0644); err != nil {
		t.Fatal(err)
	}

	// Sign package with -ttl-hours 24.
	out.Reset()
	if err := run([]string{
		"sign-package",
		"-package", pkgPath,
		"-out", sigPath,
		"-sequence", "3",
		"-ttl-hours", "24",
		"-private-key-file", privPath,
	}, &out); err != nil {
		t.Fatalf("sign-package: %v", err)
	}
	if !strings.Contains(out.String(), "signed-package keyId=acme-local-v1 sequence=3 packageId=acme.postiz packageVersion=0.1.0 platform=windows-amd64") {
		t.Fatalf("unexpected sign-package output: %s", out.String())
	}

	// Verify with {version, keys:[...]} format.
	out.Reset()
	if err := run([]string{
		"verify-package",
		"-package", pkgPath,
		"-sig", sigPath,
		"-keys", pubPath,
		"-min-sequence", "3",
	}, &out); err != nil {
		t.Fatalf("verify-package (keys array): %v", err)
	}
	if !strings.Contains(out.String(), "verified-package keyId=acme-local-v1 sequence=3 packageId=acme.postiz") {
		t.Fatalf("unexpected verify-package output: %s", out.String())
	}

	// Verify with single public key JSON object format.
	out.Reset()
	if err := run([]string{
		"verify-package",
		"-package", pkgPath,
		"-sig", sigPath,
		"-keys", singlePubPath,
		"-min-sequence", "1",
	}, &out); err != nil {
		t.Fatalf("verify-package (single key object): %v", err)
	}

	// Sign via -private-key-env.
	rawPriv, err := os.ReadFile(privPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_LOCAL_SIGN_KEY", string(rawPriv))
	envSigPath := filepath.Join(dir, "env.sig.json")
	out.Reset()
	if err := run([]string{
		"sign-package",
		"-package", pkgPath,
		"-out", envSigPath,
		"-sequence", "4",
		"-private-key-env", "TEST_LOCAL_SIGN_KEY",
	}, &out); err != nil {
		t.Fatalf("sign-package via env: %v", err)
	}
	if err := run([]string{"verify-package", "-package", pkgPath, "-sig", envSigPath, "-keys", pubPath, "-min-sequence", "4"}, &out); err != nil {
		t.Fatalf("verify-package env sig: %v", err)
	}

	// Negative 1: Sequence rollback rejected.
	if err := run([]string{"verify-package", "-package", pkgPath, "-sig", sigPath, "-keys", pubPath, "-min-sequence", "4"}, &out); err == nil {
		t.Fatal("accepted rolled-back package sequence")
	}

	// Negative 2: 1-byte archive tamper rejected.
	origZip, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatal(err)
	}
	tamperedZipPath := filepath.Join(dir, "tampered-1byte.zip")
	tamperedZip := append([]byte(nil), origZip...)
	tamperedZip[len(tamperedZip)-1] ^= 0x01
	if err := os.WriteFile(tamperedZipPath, tamperedZip, 0644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"verify-package", "-package", tamperedZipPath, "-sig", sigPath, "-keys", pubPath}, &out); err == nil {
		t.Fatal("accepted 1-byte tampered package archive")
	}

	// Negative 3: Manifest workerSha256 tamper rejected (both mismatched manifest and repacked worker).
	badWorkerManifest := map[string]any{
		"format":       "aboard.plugin.v2",
		"id":           "acme.postiz",
		"version":      "0.1.0",
		"publisher":    "acme",
		"platform":     "windows-amd64",
		"workerSha256": strings.Repeat("0", 64),
	}
	badManifestZip := filepath.Join(dir, "bad-worker-manifest.zip")
	writeTestPluginZip(t, badManifestZip, badWorkerManifest, "worker.exe", workerBytes)
	if err := run([]string{"verify-package", "-package", badManifestZip, "-sig", sigPath, "-keys", pubPath}, &out); err == nil {
		t.Fatal("accepted tampered manifest workerSha256")
	}
	// Also test tampered workerSha256 directly inside signature envelope.
	rawSig, _ := os.ReadFile(sigPath)
	var badSigEnv packageSignatureEnvelope
	_ = json.Unmarshal(rawSig, &badSigEnv)
	badSigEnv.WorkerSHA256 = strings.Repeat("f", 64)
	badSigBytes, _ := json.Marshal(badSigEnv)
	badSigPath := filepath.Join(dir, "bad-worker-sig.json")
	_ = os.WriteFile(badSigPath, badSigBytes, 0644)
	if err := run([]string{"verify-package", "-package", pkgPath, "-sig", badSigPath, "-keys", pubPath}, &out); err == nil {
		t.Fatal("accepted tampered workerSha256 in signature envelope")
	}

	// Negative 4: Expired signature rejected.
	expiredSigPath := filepath.Join(dir, "expired.sig.json")
	pastSigned := time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)
	pastExpires := time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339)
	if err := run([]string{
		"sign-package",
		"-package", pkgPath,
		"-out", expiredSigPath,
		"-sequence", "5",
		"-signed-at", pastSigned,
		"-expires-at", pastExpires,
		"-private-key-file", privPath,
	}, &out); err != nil {
		t.Fatalf("sign expired fixture: %v", err)
	}
	if err := run([]string{"verify-package", "-package", pkgPath, "-sig", expiredSigPath, "-keys", pubPath}, &out); err == nil {
		t.Fatal("accepted expired package signature")
	}

	// Negative 5: Not-yet-valid signature rejected.
	futureNotBeforeSigPath := filepath.Join(dir, "future-nb.sig.json")
	futureNotBefore := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	if err := run([]string{
		"sign-package",
		"-package", pkgPath,
		"-out", futureNotBeforeSigPath,
		"-sequence", "6",
		"-not-before", futureNotBefore,
		"-private-key-file", privPath,
	}, &out); err != nil {
		t.Fatalf("sign future notBefore fixture: %v", err)
	}
	if err := run([]string{"verify-package", "-package", pkgPath, "-sig", futureNotBeforeSigPath, "-keys", pubPath}, &out); err == nil {
		t.Fatal("accepted not-yet-valid package signature")
	}

	// Negative 6: Revoked key rejected.
	revokedPubPath := filepath.Join(dir, "revoked-pub.json")
	keysDoc.Keys[0].Status = "revoked"
	revokedBytes, _ := json.Marshal(keysDoc)
	_ = os.WriteFile(revokedPubPath, revokedBytes, 0644)
	if err := run([]string{"verify-package", "-package", pkgPath, "-sig", sigPath, "-keys", revokedPubPath}, &out); err == nil {
		t.Fatal("accepted package signature from revoked key")
	}
}

func TestCustomMarketDomainTranscriptAndDetachedSignVerify(t *testing.T) {
	payloadSHA := strings.Repeat("c", 64)
	wantTranscript := "ABOARD-CUSTOM-MARKET/v1\npayloadSha256=" + payloadSHA + "\n"
	if got := string(customMarketSigningTranscript(payloadSHA)); got != wantTranscript {
		t.Fatalf("custom market transcript mismatch:\ngot:  %q\nwant: %q", got, wantTranscript)
	}

	dir := t.TempDir()
	privPath := filepath.Join(dir, "custom-priv.json")
	pubPath := filepath.Join(dir, "custom-pub.json")
	otherPrivPath := filepath.Join(dir, "other-priv.json")
	otherPubPath := filepath.Join(dir, "other-pub.json")
	marketPath := filepath.Join(dir, "market.json")
	sigPath := filepath.Join(dir, "market.json.sig")

	catalogBytes := []byte("{\"version\":2,\"kind\":\"plugins\",\"items\":[]}\n")
	if err := os.WriteFile(marketPath, catalogBytes, 0644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"keygen", "-key-id", "acme-market-2026-v1", "-out-private", privPath, "-out-public", pubPath}, &out); err != nil {
		t.Fatalf("keygen: %v", err)
	}
	out.Reset()
	if err := run([]string{"keygen", "-key-id", "other-market-2026-v1", "-out-private", otherPrivPath, "-out-public", otherPubPath}, &out); err != nil {
		t.Fatalf("keygen other: %v", err)
	}

	var pubDoc, otherPubDoc rootKeysFile
	rawPub, _ := os.ReadFile(pubPath)
	rawOtherPub, _ := os.ReadFile(otherPubPath)
	if err := json.Unmarshal(rawPub, &pubDoc); err != nil || len(pubDoc.Keys) != 1 {
		t.Fatalf("parse pub keys: %v", err)
	}
	if err := json.Unmarshal(rawOtherPub, &otherPubDoc); err != nil || len(otherPubDoc.Keys) != 1 {
		t.Fatalf("parse other pub keys: %v", err)
	}

	// Sign with -domain custom-market.
	out.Reset()
	if err := run([]string{"sign", "-domain", "custom-market", "-market", marketPath, "-out", sigPath, "-private-key-file", privPath}, &out); err != nil {
		t.Fatalf("sign custom-market: %v", err)
	}
	if !strings.Contains(out.String(), "signed-custom-market keyId=acme-market-2026-v1 payloadSha256="+sha256Hex(catalogBytes)) {
		t.Fatalf("unexpected custom-market sign output: %s", out.String())
	}

	// Verify exact 4-field JSON envelope (Host custommarket.VerifyDetachedSignature uses DisallowUnknownFields).
	rawSig, err := os.ReadFile(sigPath)
	if err != nil {
		t.Fatal(err)
	}
	var envMap map[string]any
	if err := json.Unmarshal(rawSig, &envMap); err != nil {
		t.Fatal(err)
	}
	if len(envMap) != 4 || envMap["algorithm"] != "ed25519" || envMap["payloadSha256"] != sha256Hex(catalogBytes) {
		t.Fatalf("unexpected custom market envelope keys/values: %+v", envMap)
	}

	// Verify with -pub-key <base64>.
	out.Reset()
	if err := run([]string{"verify", "-domain", "custom-market", "-market", marketPath, "-sig", sigPath, "-pub-key", pubDoc.Keys[0].PublicKey}, &out); err != nil {
		t.Fatalf("verify custom-market (-pub-key): %v", err)
	}
	if !strings.Contains(out.String(), "verified-custom-market payloadSha256="+sha256Hex(catalogBytes)) {
		t.Fatalf("unexpected verify output: %s", out.String())
	}

	// Verify with -keys <file>.
	out.Reset()
	if err := run([]string{"verify", "-domain", "custom-market", "-ledger", marketPath, "-sig", sigPath, "-keys", pubPath}, &out); err != nil {
		t.Fatalf("verify custom-market (-keys): %v", err)
	}

	// Negative 1: Wrong public key rejected.
	if err := run([]string{"verify", "-domain", "custom-market", "-market", marketPath, "-sig", sigPath, "-pub-key", otherPubDoc.Keys[0].PublicKey}, &out); err == nil {
		t.Fatal("accepted custom-market signature verified against wrong public key")
	}

	// Negative 2: Tampered market.json rejected.
	tamperedMarket := filepath.Join(dir, "tampered-market.json")
	if err := os.WriteFile(tamperedMarket, []byte("{\"version\":2,\"kind\":\"plugins\",\"items\":[{\"id\":\"evil\"}]}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"verify", "-domain", "custom-market", "-market", tamperedMarket, "-sig", sigPath, "-pub-key", pubDoc.Keys[0].PublicKey}, &out); err == nil {
		t.Fatal("accepted tampered custom market.json")
	}

	// Negative 3: Tampered signature envelope (unknown field or bad signature bytes) rejected.
	badEnvSig := filepath.Join(dir, "bad-extra-field.sig")
	envMap["extra"] = true
	badBytes, _ := json.Marshal(envMap)
	_ = os.WriteFile(badEnvSig, badBytes, 0644)
	if err := run([]string{"verify", "-domain", "custom-market", "-market", marketPath, "-sig", badEnvSig, "-pub-key", pubDoc.Keys[0].PublicKey}, &out); err == nil {
		t.Fatal("accepted custom market signature envelope with unknown field")
	}

	// Sign with raw base64 32-byte Ed25519 seed (Host pluginworkshop/github_bootstrap.go sealed secret format)
	// via BOTH -private-key-file and -private-key-env, and confirm byte-identical signature!
	rawPrivJSON, err := os.ReadFile(privPath)
	if err != nil {
		t.Fatal(err)
	}
	var privDoc privateKeyFile
	if err := json.Unmarshal(rawPrivJSON, &privDoc); err != nil {
		t.Fatal(err)
	}
	privBytes, err := base64.StdEncoding.DecodeString(privDoc.PrivateKey)
	if err != nil || len(privBytes) != ed25519.PrivateKeySize {
		t.Fatalf("decode generated private key: len=%d err=%v", len(privBytes), err)
	}
	seedB64 := base64.StdEncoding.EncodeToString(privBytes[:ed25519.SeedSize])
	rawSeedPath := filepath.Join(dir, "raw-seed.key")
	if err := os.WriteFile(rawSeedPath, []byte(seedB64+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rawSeedSigPath := filepath.Join(dir, "market-raw-seed.json.sig")
	out.Reset()
	if err := run([]string{"sign", "-domain", "custom-market", "-market", marketPath, "-out", rawSeedSigPath, "-private-key-file", rawSeedPath}, &out); err != nil {
		t.Fatalf("sign custom-market with raw 32-byte seed file: %v", err)
	}
	rawSeedSig, err := os.ReadFile(rawSeedSigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rawSeedSig, rawSig) {
		t.Fatalf("raw 32-byte seed signature differed from JSON privateKeyFile signature:\nseed=%s\njson=%s", rawSeedSig, rawSig)
	}
	out.Reset()
	if err := run([]string{"verify", "-domain", "custom-market", "-market", marketPath, "-sig", rawSeedSigPath, "-keys", pubPath}, &out); err != nil {
		t.Fatalf("verify raw-seed custom-market sig with -keys: %v", err)
	}

	// Sign via -private-key-env with raw base64 32-byte seed.
	t.Setenv("TEST_CUSTOM_MARKET_RAW_SEED", seedB64)
	envSeedSigPath := filepath.Join(dir, "market-env-seed.json.sig")
	out.Reset()
	if err := run([]string{"sign", "-domain", "custom-market", "-market", marketPath, "-out", envSeedSigPath, "-private-key-env", "TEST_CUSTOM_MARKET_RAW_SEED"}, &out); err != nil {
		t.Fatalf("sign custom-market with raw seed env: %v", err)
	}
	if err := run([]string{"verify", "-domain", "custom-market", "-market", marketPath, "-sig", envSeedSigPath, "-pub-key", pubDoc.Keys[0].PublicKey}, &out); err != nil {
		t.Fatalf("verify env raw-seed sig: %v", err)
	}

	// Negative 4: Invalid raw key length rejected.
	badSeedPath := filepath.Join(dir, "bad-seed.key")
	_ = os.WriteFile(badSeedPath, []byte(base64.StdEncoding.EncodeToString([]byte("too-short"))+"\n"), 0600)
	if err := run([]string{"sign", "-domain", "custom-market", "-market", marketPath, "-out", filepath.Join(dir, "bad.sig"), "-private-key-file", badSeedPath}, &out); err == nil {
		t.Fatal("accepted invalid-length raw Ed25519 seed")
	}
}

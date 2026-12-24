package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

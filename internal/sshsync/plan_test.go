package sshsync

import (
	"strings"
	"testing"
)

func TestValidatePublicKeyRejectsPrivateKeysAndMalformedInputs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{name: "openssh_private_header", raw: "-----BEGIN OPENSSH PRIVATE KEY-----"},
		{name: "pem_rsa_private", raw: "-----BEGIN RSA PRIVATE KEY-----"},
		{name: "pem_pkcs8_private", raw: "-----BEGIN ENCRYPTED PRIVATE KEY-----"},
		{name: "putty_v2_header", raw: "PuTTY-User-Key-File-2: ssh-rsa"},
		{name: "putty_private_lines", raw: "Private-Lines: 6"},
		{name: "embedded_newline", raw: "ssh-ed25519 QUFBQQ==\nssh-ed25519 QkJCQg=="},
		{name: "embedded_nul", raw: "ssh-ed25519 QUFBQQ==\x00comment"},
		{name: "injected_ssh_options", raw: `command="id" ssh-ed25519 QUFBQQ== user`},
		{name: "unsupported_algorithm", raw: "ssh-dss QUFBQQ== legacy"},
		{name: "invalid_base64", raw: "ssh-ed25519 !!!not-base64!!!"},
		{name: "missing_body", raw: "ssh-ed25519"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidatePublicKey(tc.raw); err == nil {
				t.Fatalf("expected error for %s (%q)", tc.name, tc.raw)
			}
			if _, _, err := PlanManagedBlock(nil, []Key{{DeviceID: "bad", PublicKey: tc.raw}}); err == nil {
				t.Fatalf("expected PlanManagedBlock error for %s", tc.name)
			}
		})
	}
}

func TestPlanManagedBlockRejectsMalformedSentinels(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{name: "missing_end", content: Begin + "\nssh-ed25519 QUFBQQ== a\n"},
		{name: "missing_begin", content: "ssh-ed25519 QUFBQQ== a\n" + End + "\n"},
		{name: "end_before_begin", content: End + "\n" + Begin + "\n"},
		{name: "duplicate_begin", content: Begin + "\n" + Begin + "\n" + End + "\n"},
		{name: "duplicate_end", content: Begin + "\n" + End + "\n" + End + "\n"},
		{name: "two_blocks", content: Begin + "\n" + End + "\n" + Begin + "\n" + End + "\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := PlanManagedBlock([]byte(tc.content), []Key{{DeviceID: "a", PublicKey: "ssh-ed25519 QUFBQQ=="}}); err == nil {
				t.Fatalf("expected malformed managed block error for %s", tc.name)
			}
		})
	}
}

func TestPlanManagedBlockDiffAndPreservesUserOptions(t *testing.T) {
	userLine := `from="10.0.0.0/8",no-port-forwarding ssh-ed25519 VVNFUg== alice@home`
	existing := strings.Join([]string{
		"# personal comment",
		userLine,
		Begin,
		"ssh-ed25519 QUFBQQ== dev-keep",
		"ssh-ed25519 UkVNT1ZF dev-old",
		End,
		"",
	}, "\n")

	desired := []Key{
		{DeviceID: "dev-keep", PublicKey: "ssh-ed25519 QUFBQQ=="},
		{DeviceID: "dev-new", PublicKey: "ssh-ed25519 TkVX"},
	}

	plan, updated, err := PlanManagedBlock([]byte(existing), desired)
	if err != nil {
		t.Fatalf("PlanManagedBlock failed: %v", err)
	}
	if !plan.Changed {
		t.Fatal("expected Changed=true")
	}
	if len(plan.Added) != 1 || plan.Added[0].DeviceID != "dev-new" {
		t.Fatalf("unexpected Added: %+v", plan.Added)
	}
	if len(plan.Removed) != 1 || plan.Removed[0].KeyBody != "UkVNT1ZF" {
		t.Fatalf("unexpected Removed: %+v", plan.Removed)
	}
	if len(plan.Unchanged) != 1 || plan.Unchanged[0].KeyBody != "QUFBQQ==" {
		t.Fatalf("unexpected Unchanged: %+v", plan.Unchanged)
	}
	if !strings.Contains(string(updated), userLine) || !strings.Contains(string(updated), "# personal comment") {
		t.Fatalf("user content with options not preserved:\n%s", updated)
	}

	secondPlan, _, err := PlanManagedBlock(updated, desired)
	if err != nil {
		t.Fatalf("second PlanManagedBlock failed: %v", err)
	}
	if secondPlan.Changed || len(secondPlan.Added) != 0 || len(secondPlan.Removed) != 0 || len(secondPlan.Unchanged) != 2 {
		t.Fatalf("expected idempotent second plan, got %+v", secondPlan)
	}
}

func TestComputeKeySetHashSkipsInvalidAndMatchesNormalizedKeys(t *testing.T) {
	valid := []Key{
		{DeviceID: "a", PublicKey: "ssh-ed25519 QUFBQQ== comment-1"},
		{DeviceID: "b", PublicKey: "ssh-ed25519 QkJCQg=="},
	}
	withInvalid := append([]Key{{DeviceID: "bad", PublicKey: "-----BEGIN OPENSSH PRIVATE KEY-----"}}, valid...)
	if got, want := ComputeKeySetHash(withInvalid), ComputeKeySetHash(valid); got != want {
		t.Fatalf("hash mismatch: got %q want %q", got, want)
	}
}

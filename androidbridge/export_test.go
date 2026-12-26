package androidbridge

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

// TestSignerSetIsolation rejects mixed trust paths and partial debug identities.
func TestSignerSetIsolation(t *testing.T) {
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	allow := NewCertAllowlist([]string{a}, true)
	for _, caller := range [][]string{{a, b}, {b}, {b, c, a}} {
		if allow.IsAuthorized(caller, []string{b, c}) {
			t.Fatal("accepted partial signer set")
		}
	}
	if !allow.IsAuthorized([]string{c, b}, []string{b, c}) {
		t.Fatal("rejected identical active signer sets")
	}
}

// TestKotlinSources exercises reproducibility and wire parity for both host roles.
func TestKotlinSources(t *testing.T) {
	for _, pkg := range []string{"", "a..b", "foo.class", "a\nimport b", "../a"} {
		if _, err := KotlinSources(pkg, false); err == nil {
			t.Fatal("invalid namespace accepted")
		}
	}
	for _, identityOnly := range []bool{true, false} {
		files, err := KotlinSources("sample.host", identityOnly)
		if err != nil {
			t.Fatal(err)
		}
		count := 4
		if identityOnly {
			count = 2
		}
		if len(files) != count {
			t.Fatal("incorrect source selection")
		}
		again, err := KotlinSources("sample.host", identityOnly)
		if err != nil {
			t.Fatal(err)
		}
		var all string
		for i, f := range files {
			if !strings.HasPrefix(string(f.Data), "package sample.host\n") || bytes.Contains(f.Data, []byte("\r")) ||
				f.SHA256 != fmt.Sprintf("%x", sha256.Sum256(f.Data)) || !bytes.Equal(f.Data, again[i].Data) ||
				(i > 0 && files[i-1].Name >= f.Name) {
				t.Fatal("unstable Kotlin manifest")
			}
			all += string(f.Data)
		}
		constants := map[string]string{
			"AUTHORITY_SUFFIX":           IdentityProviderSuffix,
			"ACTION_IDENTITY_PROVIDER":   IdentityProviderAction,
			"METHOD_GET_NODE_ID":         IdentityMethodGetNodeID,
			"EXTRA_CALLER_NODE_ID":       IdentityExtraCallerNodeID,
			"EXTRA_CALLER_CREATED_AT_MS": IdentityExtraCallerCreatedAtMs,
			"FILE_NAME":                  IdentityFileName,
		}
		if !identityOnly {
			constants["ACTION_BRIDGE"] = BridgeServiceAction
			constants["HUB_PACKAGE"] = BridgeServicePackage
			constants["HUB_SERVICE"] = BridgeServiceClass
		}
		for name, value := range constants {
			if !strings.Contains(all, fmt.Sprintf("const val %s = %q", name, value)) {
				t.Fatalf("wire mismatch for %s", name)
			}
		}
		_, list, _ := strings.Cut(all, "val officialPackages: List<String> = listOf(")
		list, _, _ = strings.Cut(list, ")")
		var expected strings.Builder
		for _, pkg := range OfficialPackages() {
			fmt.Fprintf(&expected, "%q,", pkg)
		}
		if strings.Join(strings.Fields(list), "") != expected.String() {
			t.Fatal("candidate list mismatch")
		}
		if strings.Contains(all, "MyGoCertAllowlist.officialPackages") || strings.Contains(all, "target.writeText") {
			t.Fatal("unsafe static discovery or direct write")
		}
	}
}

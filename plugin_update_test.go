package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// `plugin update` used to pass catalog=nil into the install, so the registry
// counter-signature was never re-verified on updates and the plugin's
// registry_signed record was silently downgraded. The resolver this pins is
// what closes that: an update finds its catalog entry by source repo.
func TestFindCatalogEntryBySource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`plugins:
  - id: example
    source: github:owner/branchkit-plugin-example
    tier: approved
    manifest_sha256: abc
    registry_signature: sig
`))
	}))
	defer srv.Close()
	t.Setenv("BRANCHKIT_CATALOG_URL", srv.URL)

	// Source meta records "owner/repo" without the github: prefix; the
	// catalog carries it with. Both forms must resolve.
	for _, src := range []string{"owner/branchkit-plugin-example", "github:owner/branchkit-plugin-example", "OWNER/branchkit-plugin-example"} {
		entry := findCatalogEntryBySource(src)
		if entry == nil {
			t.Fatalf("source %q did not resolve", src)
		}
		if entry.RegistrySignature != "sig" {
			t.Fatalf("entry missing counter-sig fields: %+v", entry)
		}
	}

	if entry := findCatalogEntryBySource("owner/unlisted"); entry != nil {
		t.Fatalf("unlisted source resolved to %+v", entry)
	}
}

// `plugin update --yes` used to look up a plugin named "--yes", and
// `plugin update <id> --yes` dropped the flag, so the consent refusal's own
// advice ("pass --yes") could not be followed on this subcommand.
func TestUpdateArgsNeverReadAFlagAsThePluginID(t *testing.T) {
	cases := []struct {
		args    []string
		id      string
		yes     bool
		wantErr bool
	}{
		{nil, "", false, false},
		{[]string{"weather"}, "weather", false, false},
		{[]string{"--yes"}, "", true, false},
		{[]string{"-y"}, "", true, false},
		{[]string{"weather", "--yes"}, "weather", true, false},
		{[]string{"--yes", "weather"}, "weather", true, false},
		{[]string{"--force"}, "", false, true},
		{[]string{"weather", "clock"}, "", false, true},
	}
	for _, c := range cases {
		id, yes, err := parseUpdateArgs(c.args)
		if (err != nil) != c.wantErr {
			t.Errorf("parseUpdateArgs(%v): err = %v, want an error: %v", c.args, err, c.wantErr)
			continue
		}
		if id != c.id || yes != c.yes {
			t.Errorf("parseUpdateArgs(%v) = (%q, %v), want (%q, %v)", c.args, id, yes, c.id, c.yes)
		}
	}
}

// An unreachable catalog must degrade to nil (counter-sig soft-absent), not
// fail the update.
func TestFindCatalogEntryBySourceUnreachable(t *testing.T) {
	t.Setenv("BRANCHKIT_CATALOG_URL", "http://127.0.0.1:1/catalog.yaml")
	if entry := findCatalogEntryBySource("owner/repo"); entry != nil {
		t.Fatalf("unreachable catalog resolved to %+v", entry)
	}
}

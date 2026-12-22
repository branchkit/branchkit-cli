package main

// The macOS checks an update must pass, run by the system's own codesign and
// ditto on small bundles. They are signed ad hoc with a requirement written
// out, which stands for "signed by this certificate" without a keychain.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type testBundle struct {
	version, needs string
	requirement    string // "" leaves the bundle unsigned
	name           string
	damage         bool // change a sealed file after signing
	runs           bool // its program answers the self-check
}

func sh(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

func (b testBundle) make(t *testing.T, dir string) string {
	t.Helper()
	if b.name == "" {
		b.name = macAppName
	}
	bundle := filepath.Join(dir, b.name)
	sealed := filepath.Join(bundle, "Contents", "Resources", "sealed.txt")
	for _, d := range []string{"MacOS", "Resources"} {
		if err := os.MkdirAll(filepath.Join(bundle, "Contents", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// macOS kills a copy of its own programs signed by anybody else; this
	// test's program runs, and answers (app_install_test.go).
	program := "/usr/bin/true"
	if b.runs {
		program = os.Args[0]
	}
	sh(t, "/bin/cp", program, filepath.Join(bundle, "Contents", "MacOS", macExecutable))
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.example.update-test</string>
<key>CFBundleExecutable</key><string>%s</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>%s</string>
<key>LSMinimumSystemVersion</key><string>%s</string></dict></plist>`, macExecutable, b.version, b.needs)
	if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sealed, []byte("sealed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b.requirement == "" {
		sh(t, "/usr/bin/codesign", "--remove-signature", filepath.Join(bundle, "Contents", "MacOS", macExecutable))
		return bundle
	}
	sh(t, "/usr/bin/codesign", "--force", "--sign", "-", "--requirements", "=designated => "+b.requirement, bundle)
	if b.damage {
		if err := os.WriteFile(sealed, []byte("changed"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return bundle
}

func TestMacAppPrepare(t *testing.T) {
	good := testBundle{version: "0.2.0", needs: "11.0", requirement: `identifier "com.example.update-test"`}
	with := func(change func(*testBundle)) testBundle { b := good; change(&b); return b }

	for name, tc := range map[string]struct {
		installed testBundle
		update    testBundle
		says      string // "" = accepted
	}{
		"the next version": {installed: with(func(b *testBundle) { b.version = "0.1.0" }), update: with(func(b *testBundle) { b.runs = true })},
		"another signer": {installed: good, says: "not signed by the certificate",
			update: with(func(b *testBundle) { b.requirement = `identifier "com.example.update-test" and anchor apple` })},
		"unsigned":               {installed: good, update: with(func(b *testBundle) { b.requirement = "" }), says: "not signed"},
		"changed after signing":  {installed: good, update: with(func(b *testBundle) { b.damage = true }), says: "signature is not valid"},
		"another version inside": {installed: good, update: with(func(b *testBundle) { b.version = "0.1.9" }), says: "says it is version 0.1.9"},
		"a later macOS":          {installed: good, update: with(func(b *testBundle) { b.needs = "99.0" }), says: "needs macOS 99.0"},
		"one that does not run":  {installed: good, update: good, says: "does not run on this computer"},
		"another app":            {installed: good, update: with(func(b *testBundle) { b.name = "Other.app" }), says: "does not hold BranchKit.app"},
		"an unsigned install":    {installed: with(func(b *testBundle) { b.requirement = "" }), update: good, says: "cannot be updated in place"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dirs := map[string]string{}
			for _, d := range []string{"installed", "update", "staging"} {
				dirs[d] = filepath.Join(root, d)
				if err := os.Mkdir(dirs[d], 0o755); err != nil {
					t.Fatal(err)
				}
			}
			installed := tc.installed.make(t, dirs["installed"])
			zip := filepath.Join(root, "update.zip")
			sh(t, "/usr/bin/ditto", "-c", "-k", "--keepParent", tc.update.make(t, dirs["update"]), zip)

			next, err := macApp{bundle: installed, check: checkRuns}.prepare(appDownloadResult{Path: zip, Version: "0.2.0"}, dirs["staging"])
			if tc.says != "" {
				if err == nil || !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("error = %v, want %q", err, tc.says)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if next != filepath.Join(dirs["staging"], macAppName) {
				t.Errorf("prepared %s", next)
			}
		})
	}
}

// The real process list names this test's own program.
func TestMacProcessList(t *testing.T) {
	out, err := systemTool("/bin/ps", "-axo", "uid=,pid=,ppid=,comm=")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, others := pidOfProgram(out, os.Getuid(), exe); got != os.Getpid() || others {
		t.Errorf("pid = %d (others %v), want this process, %d", got, others, os.Getpid())
	}
}

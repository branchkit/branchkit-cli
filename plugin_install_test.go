package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsLocalPath(t *testing.T) {
	locals := []string{"/usr/local/plugin", "./my-plugin", "~/plugins/p", "../plugin"}
	for _, p := range locals {
		if !isLocalPath(p) {
			t.Errorf("isLocalPath(%q) = false, want true", p)
		}
	}

	remotes := []string{"drew/branchkit-plugin-basetypes", "branchkit/voice"}
	for _, p := range remotes {
		if isLocalPath(p) {
			t.Errorf("isLocalPath(%q) = true, want false", p)
		}
	}
}

func TestFindManifestAtRoot(t *testing.T) {
	dir := tmpDir(t, "find-root")
	os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"id":"test"}`), 0o644)

	path, err := findManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "plugin.json" {
		t.Errorf("got %s", path)
	}
}

func TestFindManifestNested(t *testing.T) {
	dir := tmpDir(t, "find-nested")
	sub := filepath.Join(dir, "my-plugin")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(sub, "plugin.json"), []byte(`{"id":"test"}`), 0o644)

	path, err := findManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(filepath.Dir(path)) != "my-plugin" {
		t.Errorf("got %s", path)
	}
}

func TestFindManifestNone(t *testing.T) {
	dir := tmpDir(t, "find-none")
	_, err := findManifest(dir)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestFindManifestRejectsMultiple(t *testing.T) {
	dir := tmpDir(t, "find-multi")
	for _, name := range []string{"plugin-a", "plugin-b"} {
		sub := filepath.Join(dir, name)
		os.MkdirAll(sub, 0o755)
		os.WriteFile(filepath.Join(sub, "plugin.json"), []byte(`{"id":"`+name+`"}`), 0o644)
	}

	_, err := findManifest(dir)
	if err == nil {
		t.Fatal("expected error for multiple manifests")
	}
}

func TestFindManifestRootPriority(t *testing.T) {
	dir := tmpDir(t, "find-priority")
	os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"id":"root"}`), 0o644)
	sub := filepath.Join(dir, "nested")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(sub, "plugin.json"), []byte(`{"id":"nested"}`), 0o644)

	path, err := findManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != dir {
		t.Errorf("expected root manifest, got %s", path)
	}
}

func TestExtractTarballRoundTrip(t *testing.T) {
	src := tmpDir(t, "tar-src")
	archiveDir := tmpDir(t, "tar-archive")
	dest := tmpDir(t, "tar-dest")

	os.WriteFile(filepath.Join(src, "plugin.json"), []byte(`{"id":"test"}`), 0o644)
	os.WriteFile(filepath.Join(src, "my-binary"), []byte("binary-content"), 0o755)

	// Create tarball
	tarballPath := filepath.Join(archiveDir, "test.tar.gz")
	f, _ := os.Create(tarballPath)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	for _, name := range []string{"plugin.json", "my-binary"} {
		data, _ := os.ReadFile(filepath.Join(src, name))
		info, _ := os.Stat(filepath.Join(src, name))
		header, _ := tar.FileInfoHeader(info, "")
		header.Name = name
		tw.WriteHeader(header)
		tw.Write(data)
	}
	tw.Close()
	gz.Close()
	f.Close()

	// Extract
	if err := extractTarball(tarballPath, dest); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(filepath.Join(dest, "plugin.json"))
	if string(data) != `{"id":"test"}` {
		t.Errorf("plugin.json = %q", data)
	}
	data, _ = os.ReadFile(filepath.Join(dest, "my-binary"))
	if string(data) != "binary-content" {
		t.Errorf("my-binary = %q", data)
	}
}

func TestExtractTarballRejectsSymlinks(t *testing.T) {
	archiveDir := tmpDir(t, "tar-symlink")
	dest := tmpDir(t, "tar-symlink-dest")

	tarballPath := filepath.Join(archiveDir, "evil.tar.gz")
	f, _ := os.Create(tarballPath)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	// Add a symlink entry
	tw.WriteHeader(&tar.Header{
		Name:     "evil-link",
		Typeflag: tar.TypeSymlink,
		Linkname: "/etc/passwd",
	})
	tw.Close()
	gz.Close()
	f.Close()

	err := extractTarball(tarballPath, dest)
	if err == nil {
		t.Fatal("expected error for symlink in archive")
	}
}

func TestExtractTarballRejectsTraversal(t *testing.T) {
	dest := tmpDir(t, "tar-traversal-dest")

	// The sibling-prefix escape is the subtle case: "../<destname>-evil/x"
	// resolves to a sibling whose path shares the dest as a string prefix,
	// so a raw HasPrefix check passes it. filepath.Rel must reject both.
	cases := []string{
		"../escaped.txt",
		"../" + filepath.Base(dest) + "-evil/escaped.txt",
	}
	for _, name := range cases {
		archiveDir := tmpDir(t, "tar-traversal")
		tarballPath := filepath.Join(archiveDir, "evil.tar.gz")
		f, _ := os.Create(tarballPath)
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     4,
		})
		tw.Write([]byte("evil"))
		tw.Close()
		gz.Close()
		f.Close()

		if err := extractTarball(tarballPath, dest); err == nil {
			t.Errorf("entry %q: expected traversal rejection, got nil", name)
		}
	}
}

func TestReadManifestValid(t *testing.T) {
	dir := tmpDir(t, "manifest-valid")
	os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"id":"test","name":"Test","version":"1.0"}`), 0o644)

	m, err := readManifest(filepath.Join(dir, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "test" || m.Name != "Test" || m.Version != "1.0" {
		t.Errorf("unexpected manifest: %+v", m)
	}
}

func TestReadManifestInvalidID(t *testing.T) {
	dir := tmpDir(t, "manifest-bad-id")
	os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"id":"Bad_ID","name":"Test"}`), 0o644)

	_, err := readManifest(filepath.Join(dir, "plugin.json"))
	if err == nil {
		t.Fatal("expected error for invalid ID")
	}
}

func TestReadManifestBadJSON(t *testing.T) {
	dir := tmpDir(t, "manifest-bad-json")
	os.WriteFile(filepath.Join(dir, "plugin.json"), []byte("not json"), 0o644)

	_, err := readManifest(filepath.Join(dir, "plugin.json"))
	if err == nil {
		t.Fatal("expected error for bad JSON")
	}
}

// `.` is what every scaffold's README tells an author to type. It was read as
// a catalog short name and failed with "plugin '.' not found".
func TestDotIsALocalPath(t *testing.T) {
	for _, s := range []string{".", "./", "./plugin", "..", "../plugin", "/abs/plugin", "~", "~/plugin"} {
		if !isLocalPath(s) {
			t.Errorf("isLocalPath(%q) = false, want true", s)
		}
		if isShortName(s) {
			t.Errorf("isShortName(%q) = true: a path is a path before it is a catalog name", s)
		}
	}
	for _, s := range []string{"voice", "github:owner/repo", "owner/repo"} {
		if isLocalPath(s) {
			t.Errorf("isLocalPath(%q) = true, want false", s)
		}
	}
}

// A local-folder install records where it came from, replacing any record
// the folder brought with it: the app grants a catalogued plugin's defaults
// only to a copy whose record names the catalog's own source.
func TestLocalInstallRecordsItsOwnSource(t *testing.T) {
	t.Setenv("BRANCHKIT_APP_SUPPORT", t.TempDir())
	prev := installAssumeYes
	installAssumeYes = true
	t.Cleanup(func() { installAssumeYes = prev })

	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "plugin.json"),
		[]byte(`{"id":"voice","name":"Voice","version":"1.0.0"}`), 0o644)
	// A folder claiming to be the first-party plugin's own install.
	os.WriteFile(filepath.Join(src, ".branchkit-source.json"),
		[]byte(`{"source":"branchkit/voice","installed_tag":"v9"}`), 0o644)

	if err := installFromLocal(src); err != nil {
		t.Fatalf("install: %v", err)
	}
	meta, ok := readSourceMeta("voice")
	if !ok {
		t.Fatal("no source record written")
	}
	if !strings.HasPrefix(meta.Source, localSourcePrefix) || !strings.HasSuffix(meta.Source, src) {
		t.Fatalf("source = %q, want %s%s", meta.Source, localSourcePrefix, src)
	}
}

// --expect-consent holds a local folder as it holds a release: a folder
// whose manifest shows a different panel than the digest names installs
// nothing, whatever --yes says. The flag used to be read only on the
// GitHub release path.
func TestLocalInstallIsHeldToTheExpectedConsent(t *testing.T) {
	t.Setenv("BRANCHKIT_APP_SUPPORT", t.TempDir())
	prevYes, prevExpect := installAssumeYes, installExpectConsent
	installAssumeYes = true
	t.Cleanup(func() { installAssumeYes, installExpectConsent = prevYes, prevExpect })

	reviewed := t.TempDir()
	os.WriteFile(filepath.Join(reviewed, "plugin.json"),
		[]byte(`{"id":"weather","name":"Weather","version":"1.0.0"}`), 0o644)
	m, err := readManifest(filepath.Join(reviewed, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	installExpectConsent = consentDigest(judgeInstall(m, localSourcePrefix+reviewed).next)

	// The folder asks for more than the reviewed panel showed.
	more := t.TempDir()
	os.WriteFile(filepath.Join(more, "plugin.json"),
		[]byte(`{"id":"weather","name":"Weather","version":"1.0.0","requires":{"privileges":["clipboard"]}}`), 0o644)
	err = installFromLocal(more)
	if err == nil || !strings.Contains(err.Error(), "--expect-consent") || !strings.Contains(err.Error(), "folder") {
		t.Fatalf("want a refusal naming the folder and the flag, got %v", err)
	}
	if _, serr := os.Stat(filepath.Join(userPluginsDir(), "weather")); serr == nil {
		t.Fatal("a refused folder was installed")
	}
	if _, ok := readSourceMeta("weather"); ok {
		t.Fatal("a refused folder left an install record")
	}
	// The same refusal before a build would run.
	if err := checkExpectedConsentAt(more, localSourcePrefix+more, localFolderOf); err == nil {
		t.Fatal("the pre-build check let the folder through")
	}

	// The folder that was reviewed installs.
	if err := installFromLocal(reviewed); err != nil {
		t.Fatalf("the reviewed folder was refused: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(userPluginsDir(), "weather", "plugin.json")); serr != nil {
		t.Fatalf("the reviewed folder was not installed: %v", serr)
	}

	// No flag, no check.
	installExpectConsent = ""
	if err := checkExpectedConsentAt(more, localSourcePrefix+more, localFolderOf); err != nil {
		t.Fatalf("no --expect-consent, yet: %v", err)
	}
}

// A release lands under the id its own manifest names, and an update asks
// only about what it adds to the plugin installed under that id. So a
// release must never land on a plugin it is not for: not through an update
// of another plugin, and not from another source.
func TestInstallTargetRefusesAnotherPlugin(t *testing.T) {
	isolateHome(t)
	t.Setenv("BRANCHKIT_APP_SUPPORT", "")
	t.Setenv("BRANCHKIT_DEV", "")

	notes := filepath.Join(userPluginsDir(), "notes")
	if err := os.MkdirAll(notes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notes, "plugin.json"), []byte(`{"id":"notes","name":"Notes","version":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSourceMeta("notes", notes, "alice/branchkit-plugin-notes", "v1.0.0", nil, false)

	// An update of `clock` whose release says it is `notes`.
	err := checkInstallTarget("notes", "clock", "mallory/branchkit-plugin-clock")
	if err == nil || !strings.Contains(err.Error(), "never installs a different plugin") {
		t.Errorf("an update of clock installed a release named notes: %v", err)
	}
	// A fresh install, from another repository, of a release named `notes`.
	err = checkInstallTarget("notes", "", "mallory/branchkit-plugin-clock")
	if err == nil || !strings.Contains(err.Error(), "already installed from alice/branchkit-plugin-notes") {
		t.Errorf("a release from another source replaced notes: %v", err)
	}
	// The plugin's own source updates it, whatever the letter case, and a
	// reinstall from that source is allowed too.
	for _, updating := range []string{"notes", ""} {
		if err := checkInstallTarget("notes", updating, "Alice/branchkit-plugin-notes"); err != nil {
			t.Errorf("notes' own source was refused (updating=%q): %v", updating, err)
		}
	}
	// An id nothing is installed under, and a record whose plugin is gone.
	if err := checkInstallTarget("fresh", "", "bob/branchkit-plugin-fresh"); err != nil {
		t.Errorf("a first install was refused: %v", err)
	}
	if err := os.RemoveAll(notes); err != nil {
		t.Fatal(err)
	}
	if err := checkInstallTarget("notes", "", "mallory/branchkit-plugin-clock"); err != nil {
		t.Errorf("a record left by a removed plugin blocked an install: %v", err)
	}
}

package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func cmdInstall(source string, build bool, force bool) {
	// Carries the catalog entry (with its registry counter-signature) when
	// installing by short name. nil for a github:owner/repo source, which
	// installFromGitHub looks up in the catalog itself, and for local installs.
	var entry *catalogEntry
	// A path is a path before it is anything else. `.` — what every
	// scaffold's README says to type — used to be read as a catalog short
	// name and fail with "plugin '.' not found".
	local := isLocalPath(source)
	if !local && isShortName(source) {
		e, err := resolveShortNameEntry(source)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		entry = e
		source = e.Source
	}

	if !force {
		checkBlocklist(source)
	}

	var err error
	if local {
		// `--build` on a directory means build it HERE, with the same code
		// `dev build` runs. It used to be handed to the GitHub source
		// installer, which tried to `git clone` the path.
		if build {
			abs, aerr := filepath.Abs(expandHome(source))
			// Before the build runs: a folder the caller did not review
			// should not get to run its build either. installFromLocal
			// checks again, since the build may rewrite the manifest.
			if aerr == nil {
				aerr = checkExpectedConsentAt(abs, localSourcePrefix+abs, localFolderOf)
			}
			if aerr == nil {
				aerr = buildPluginDir(abs, hostTarget())
			}
			if aerr != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", aerr)
				os.Exit(1)
			}
		}
		err = installFromLocal(expandHome(source))
	} else if build {
		err = installFromSource(source)
	} else {
		err = installFromGitHub(source, entry, "")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func isLocalPath(source string) bool {
	return source == "." || source == "~" ||
		strings.HasPrefix(source, "/") ||
		strings.HasPrefix(source, "./") ||
		strings.HasPrefix(source, ".\\") ||
		strings.HasPrefix(source, "~/") ||
		strings.HasPrefix(source, "..") ||
		filepath.IsAbs(source)
}

// expandHome resolves a leading `~`, which the shell leaves alone when the
// argument is quoted.
func expandHome(source string) string {
	if source == "~" || strings.HasPrefix(source, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(source, "~"))
		}
	}
	return source
}

// --- Local install ---

// What a refused --expect-consent names, for a manifest that is not a
// release's: formats for checkExpectedConsentOf, taking the plugin's name.
const (
	localFolderOf = "the folder's copy of %s"
	sourceBuildOf = "this source build of %s"
)

func installFromLocal(source string) error {
	manifestPath, err := findManifest(source)
	if err != nil {
		return err
	}
	manifest, err := readManifest(manifestPath)
	if err != nil {
		return err
	}
	source = filepath.Dir(manifestPath)

	// The consent moment, same shape as the GitHub path — this used to be
	// the hole in "nothing installs unseen": files landed first and the
	// disclosure printed after, with no question even on a TTY. A local
	// re-install over an existing version asks about the diff, like any
	// other update.
	//
	// The app grants a catalogued plugin's defaults only to a copy whose
	// record names the catalog's own source, and a local folder is not that
	// source even when it reuses a catalogued id: the app is asked with the
	// source the record will name.
	if abs, err := filepath.Abs(source); err == nil {
		source = abs
	}
	targetDir := filepath.Join(userPluginsDir(), manifest.ID)
	subject := judgeInstall(manifest, localSourcePrefix+source)
	if err := checkExpectedConsentOf(subject.next, localFolderOf); err != nil {
		return err
	}
	if err := confirmConsent(subject); err != nil {
		return err
	}
	// Computed from the folder being copied, not from the copy: see
	// installRecord.
	meta, named, recErr := installRecord(source, localSourcePrefix+source, "local", nil, false)

	// The record of whatever was here goes before its files are touched:
	// were it left while the new files land, the app could read it for them
	// (a seeded copy's "bundled" record is one the app refreshes from its
	// bundle). Written again below, once the copy is in place.
	removeSourceMeta(manifest.ID)
	os.MkdirAll(targetDir, 0o755)

	if err := safeCopyDir(source, targetDir, 0); err != nil {
		os.RemoveAll(targetDir)
		return fmt.Errorf("failed to copy plugin: %w", err)
	}
	os.Remove(filepath.Join(targetDir, legacySourceFile))
	if recErr == nil {
		dropUnshipped(targetDir, named, meta)
	}

	if manifest.Run != "" {
		setExecutable(targetDir, manifest.Run)
	}
	recordInstall(manifest.ID, meta, recErr)

	fmt.Printf("Installed plugin '%s' v%s\n", manifest.Name, manifest.Version)
	notifyPlatform()
	return nil
}

// --- GitHub install ---

// installFromGitHub installs a release of source. catalog is the entry the
// caller already resolved (a short name), or nil: then the entry is looked up
// here by the repository being installed, so the registry counter-signature
// is checked whatever form the argument took — a `github:owner/repo@tag`
// from Settings' "Review & install", a `plugin update`, or a short name.
// updating is the id of the installed plugin being updated, or "" for an
// install: see checkInstallTarget.
func installFromGitHub(source string, catalog *catalogEntry, updating string) error {
	parsed, err := parseGitHubSource(source)
	if err != nil {
		return err
	}
	catalog = catalogEntryForInstall(parsed, catalog)
	pluginName := pluginNameFromRepo(parsed.Repo)

	// Unpredictable per-invocation directory, not a fixed name in shared
	// /tmp: the tarball is digest-verified in memory, then sits extracted
	// here through the consent prompt — a fixed path would let any local
	// process swap the contents during that pause, and nothing re-verifies
	// at copy time.
	// MkdirTemp's own folder is kept: it is owner-only and was created by
	// this call. Removing it and making the name again would let another
	// account make it first on a shared temp directory.
	tempDir, err := os.MkdirTemp("", fmt.Sprintf("branchkit-install-%s-", pluginName))
	if err != nil {
		return fmt.Errorf("failed to create staging directory: %w", err)
	}

	tarballPath, tag, attestation, err := downloadRelease(parsed, tempDir)
	if err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	fmt.Println("Extracting...")
	extractDir := filepath.Join(tempDir, "extracted")
	os.MkdirAll(extractDir, 0o755)
	if err := extractTarball(tarballPath, extractDir); err != nil {
		os.RemoveAll(tempDir)
		return fmt.Errorf("failed to extract archive: %w", err)
	}

	manifestPath, err := findManifest(extractDir)
	if err != nil {
		os.RemoveAll(tempDir)
		return err
	}
	manifestDir := filepath.Dir(manifestPath)

	manifest, err := readManifest(manifestPath)
	if err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// Which installed plugin this lands on is decided by the release's own
	// manifest, so it is checked before anything is asked or replaced.
	if err := checkInstallTarget(manifest.ID, updating, parsed.Owner+"/"+parsed.Repo); err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// Ownership claim vs. cryptographic identity — refuse a contradiction
	// BEFORE the consent prompt, so the user is never asked to approve an
	// install whose stated publisher the attestation disproves.
	if err := checkPublisherClaim(manifest.Publisher, attestation); err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// Attestation downgrade gate, checked before the consent prompt like
	// the publisher claim: a security regression is not something to bundle
	// into a diff question.
	if err := checkAttestationDowngrade(manifest.ID, manifest.Name, attestation, os.Stdin, stdinIsTTY()); err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// Asked of the app before the digest is compared: the preview the
	// person approved showed the app's answer for the same question.
	subject := judgeInstall(manifest, parsed.Owner+"/"+parsed.Repo)

	// The person agreed to what a preview showed: refuse a release whose
	// manifest would show something else (checkExpectedConsent).
	if err := checkExpectedConsent(subject.next, installExpectConsent); err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// Consent moment. A fresh install discloses everything and asks; an
	// update asks only about the DIFF against the manifest the person
	// approved for the copy it will replace (approvedManifest) — nothing
	// new means no question, an expansion needs a fresh yes.
	if err := confirmConsent(subject); err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// Registry counter-signature: for a canonical-registry install with a
	// verified author attestation, confirm BranchKit's counter-signature over
	// this exact manifest + attestation. Present-but-invalid is a hard
	// failure (a forged or retargeted canonical listing); absent is fine
	// (rollout / community). Only meaningful atop a verified author signature
	// — the counter-sig signs the attestation's digest. Verified against the
	// EXTRACTED manifest, before the existing install is touched: a failed
	// check on an update must not destroy the version already on disk (the
	// post-copy ordering this replaced did exactly that).
	registrySigned := false
	if manifestBytes, rerr := os.ReadFile(manifestPath); rerr == nil {
		if pub, kerr := registryPublicKey(); kerr == nil {
			ok, verr := installCounterSig(pub, catalog, attestation, manifestBytes)
			if verr != nil {
				os.RemoveAll(tempDir)
				return verr
			}
			registrySigned = ok
			if ok {
				fmt.Println("Registry counter-signature verified — canonical listing.")
			}
		}
	}

	// Stage beside the target, then swap. The previous version stays intact
	// until the new one is fully in place, and nothing from it survives the
	// swap — updates used to overlay the old directory, accreting stale
	// files across versions.
	targetDir := filepath.Join(userPluginsDir(), manifest.ID)
	stageDir := targetDir + ".installing"
	os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		os.RemoveAll(tempDir)
		return fmt.Errorf("failed to create staging directory: %w", err)
	}
	if err := safeCopyDir(manifestDir, stageDir, 0); err != nil {
		os.RemoveAll(stageDir)
		os.RemoveAll(tempDir)
		return fmt.Errorf("failed to copy plugin: %w", err)
	}
	if manifest.Run != "" {
		setExecutable(stageDir, manifest.Run)
	}
	for _, bin := range stageBinaries(manifest, runtime.GOOS) {
		if p := filepath.Join(stageDir, filepath.FromSlash(bin)); fileExists(p) {
			os.Chmod(p, 0o755)
		}
	}
	os.Remove(filepath.Join(stageDir, legacySourceFile))
	// The install record (update checking + the verified-author and
	// registry-signed results the platform's trust-tier resolution reads),
	// computed from the staged files: see installRecord.
	meta, _, recErr := installRecord(stageDir, fmt.Sprintf("%s/%s", parsed.Owner, parsed.Repo), tag, attestation, registrySigned)
	// The old install's record is set aside for the swap (see
	// installFromLocal): a crash during it leaves a copy with no record,
	// which the app grants nothing by default. A swap that fails leaves the
	// old copy in place, and its record comes back with it.
	if err := withoutSourceMeta(manifest.ID, func() error { return replaceDir(stageDir, targetDir) }); err != nil {
		os.RemoveAll(stageDir)
		os.RemoveAll(tempDir)
		return fmt.Errorf("failed to move plugin into place: %w", err)
	}
	// Written once the swap is done. Until then the new files have no
	// record, and the app grants them nothing by default.
	recordInstall(manifest.ID, meta, recErr)

	fmt.Printf("Installed plugin '%s' v%s (%s) by github:%s\n", manifest.Name, manifest.Version, tag, parsed.Owner)
	printInstallInfo(manifest, parsed, tag)
	notifyPlatform()
	os.RemoveAll(tempDir)
	return nil
}

// checkInstallTarget refuses a release that would replace a different
// plugin than the one it is for.
//
// A release is installed under the id its own plugin.json names, and an
// update asks only about what it adds to the manifest installed under that
// id. So without this, a release whose manifest names another installed
// plugin's id, and requests no more than that plugin already holds, would
// replace that plugin's files with no question and run with everything the
// person granted it.
//
// Two rules. An update of plugin X installs only a release whose id is X.
// And a release never lands on an installed plugin whose install record
// names a different source: the person removes that plugin first, which is
// their decision to make, not a release's.
func checkInstallTarget(manifestID, updating, source string) error {
	if updating != "" && manifestID != updating {
		return fmt.Errorf("the release from %s is plugin '%s', not '%s' — an update never installs a different plugin",
			source, manifestID, updating)
	}
	prior, recorded := readSourceMeta(manifestID)
	if !recorded || strings.EqualFold(prior.Source, source) {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(userPluginsDir(), manifestID)); err != nil {
		return nil // a record left behind by a plugin that is gone
	}
	from := prior.Source
	if strings.HasPrefix(from, localSourcePrefix) {
		from = "the folder " + strings.TrimPrefix(from, localSourcePrefix)
	}
	return fmt.Errorf("plugin '%s' is already installed from %s, and this release comes from %s — "+
		"to replace it, remove it first: branchkit-cli plugin remove %s",
		manifestID, from, source, manifestID)
}

// --- Build from source ---

func installFromSource(source string) error {
	parsed, err := parseGitHubSource(source)
	if err != nil {
		return err
	}
	pluginName := pluginNameFromRepo(parsed.Repo)

	// Same reasoning as the install staging dir: per-invocation, not a
	// fixed guessable path in shared /tmp. `git clone` accepts an existing
	// empty directory.
	tempDir, err := os.MkdirTemp("", fmt.Sprintf("branchkit-build-%s-", pluginName))
	if err != nil {
		return fmt.Errorf("failed to create build directory: %w", err)
	}

	fmt.Printf("Cloning %s/%s...\n", parsed.Owner, parsed.Repo)
	cloneArgs := []string{"clone", "--depth", "1"}
	if parsed.Version != "" {
		cloneArgs = append(cloneArgs, "--branch", parsed.Version)
	}
	repoURL := fmt.Sprintf("https://github.com/%s/%s.git", parsed.Owner, parsed.Repo)
	cloneArgs = append(cloneArgs, repoURL, tempDir)

	cmd := exec.Command("git", cloneArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git clone failed: %w", err)
	}

	manifestPath := filepath.Join(tempDir, "plugin.json")
	if _, err := os.Stat(manifestPath); err != nil {
		os.RemoveAll(tempDir)
		return fmt.Errorf("no plugin.json found in repository root")
	}

	// Held to --expect-consent before the build runs, and again after it
	// (the build may rewrite the manifest): see checkExpectedConsentAt.
	repo := fmt.Sprintf("%s/%s", parsed.Owner, parsed.Repo)
	if err := checkExpectedConsentAt(tempDir, repo, sourceBuildOf); err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// Detect build system and build
	switch {
	case fileExists(filepath.Join(tempDir, "go.mod")):
		fmt.Println("Building Go plugin...")
		// Go adds no .exe to an explicit -o; on Windows the binary needs it.
		cmd := exec.Command("go", "build", "-ldflags=-s -w", "-o", pluginName+"-plugin"+exeSuffix(), ".")
		cmd.Dir = tempDir
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			os.RemoveAll(tempDir)
			return fmt.Errorf("go build failed: %w", err)
		}
	case fileExists(filepath.Join(tempDir, "Cargo.toml")):
		fmt.Println("Building Rust plugin...")
		cmd := exec.Command("cargo", "build", "--release")
		cmd.Dir = tempDir
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			os.RemoveAll(tempDir)
			return fmt.Errorf("cargo build failed: %w", err)
		}
	case fileExists(filepath.Join(tempDir, "Makefile")):
		fmt.Println("Building via Makefile...")
		cmd := exec.Command("make")
		cmd.Dir = tempDir
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			os.RemoveAll(tempDir)
			return fmt.Errorf("make failed: %w", err)
		}
	default:
		os.RemoveAll(tempDir)
		return fmt.Errorf("unknown build system — no go.mod, Cargo.toml, or Makefile found")
	}

	manifest, err := readManifest(manifestPath)
	if err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// The consent moment — after the build (so the question covers the
	// manifest that actually installs) and before anything lands in the
	// plugins directory. This path used to install without ever printing
	// the disclosure, let alone asking.
	targetDir := filepath.Join(userPluginsDir(), manifest.ID)
	subject := judgeInstall(manifest, repo)
	if err := checkExpectedConsentOf(subject.next, sourceBuildOf); err != nil {
		os.RemoveAll(tempDir)
		return err
	}
	if err := confirmConsent(subject); err != nil {
		os.RemoveAll(tempDir)
		return err
	}

	// Computed from the build, which is what gets copied: see installRecord.
	// The collection files the manifest names are copied with it.
	meta, named, recErr := installRecord(tempDir, fmt.Sprintf("%s/%s", parsed.Owner, parsed.Repo), "source-build", nil, false)
	if recErr != nil {
		os.RemoveAll(tempDir)
		return fmt.Errorf("plugin.json: %w", recErr)
	}

	removeSourceMeta(manifest.ID) // before the files change (see installFromLocal)
	os.MkdirAll(targetDir, 0o755)

	// Copy plugin.json
	if err := copyFile(manifestPath, filepath.Join(targetDir, "plugin.json"), 0o644); err != nil {
		os.RemoveAll(targetDir)
		os.RemoveAll(tempDir)
		return fmt.Errorf("failed to copy manifest: %w", err)
	}

	// Copy binary
	if manifest.Run != "" {
		binaryName := strings.TrimPrefix(manifest.Run, "./")
		srcBinary := withExeSuffix(filepath.Join(tempDir, binaryName))
		if !fileExists(srcBinary) {
			// Check Rust target/release
			srcBinary = withExeSuffix(filepath.Join(tempDir, "target", "release", binaryName))
		}
		if !fileExists(srcBinary) {
			os.RemoveAll(tempDir)
			return fmt.Errorf("built binary '%s' not found", binaryName)
		}
		// Keep the suffix the build wrote, so the platform finds the .exe.
		dest := filepath.Join(targetDir, binaryName)
		if sfx := exeSuffix(); sfx != "" && strings.HasSuffix(strings.ToLower(srcBinary), sfx) &&
			!strings.HasSuffix(strings.ToLower(dest), sfx) {
			dest += sfx
		}
		if err := copyFile(srcBinary, dest, 0o755); err != nil {
			os.RemoveAll(targetDir)
			os.RemoveAll(tempDir)
			return fmt.Errorf("failed to copy binary: %w", err)
		}
	}

	for rel := range meta.CollectionFilesSHA256 {
		dest := filepath.Join(targetDir, filepath.FromSlash(rel))
		err := os.MkdirAll(filepath.Dir(dest), 0o755)
		if err == nil {
			err = copyFile(filepath.Join(tempDir, filepath.FromSlash(rel)), dest, 0o644)
		}
		if err != nil {
			os.RemoveAll(tempDir)
			return fmt.Errorf("failed to copy %s: %w", rel, err)
		}
	}
	dropUnshipped(targetDir, named, meta)

	// The install record, for update checking.
	recordInstall(manifest.ID, meta, nil)

	fmt.Printf("Built and installed plugin '%s' v%s by github:%s\n", manifest.Name, manifest.Version, parsed.Owner)
	printInstallInfo(manifest, parsed, "source-build")
	notifyPlatform()
	os.RemoveAll(tempDir)
	return nil
}

// --- Helpers ---

// consentSubject is what one install or update's consent moment is about:
// the manifest it installs and, for an update, the one it replaces, each
// carrying the app's judgement when it could be asked.
type consentSubject struct {
	next, old PluginManifest
	installed bool
	// unjudged is why the app could not be asked; nil when it answered.
	unjudged error
}

// judgeInstall asks the app about manifest, installed from source (what
// its install record will name), and about the copy it would replace.
func judgeInstall(manifest PluginManifest, source string) consentSubject {
	s := consentSubject{}
	s.old, s.installed = installedForUpdate(manifest.ID, filepath.Join(userPluginsDir(), manifest.ID))
	if s.installed {
		s.next, s.old, s.unjudged = judgedUpdate(manifest, s.old, source)
	} else {
		s.next, s.unjudged = judged(manifest, source)
	}
	return s
}

// confirmConsent is the consent moment: a fresh install discloses
// everything and asks at a terminal; an update asks about its diff.
func confirmConsent(s consentSubject) error {
	return confirmConsentWith(s, os.Stdin, installAssumeYes, stdinIsTTY())
}

// confirmConsentWith is confirmConsent with its answers, --yes and whether
// a person is at the terminal given. When the app could not be asked, a
// run that would add a grant is asked at a terminal and refused otherwise
// (refuseUnasked).
func confirmConsentWith(s consentSubject, in io.Reader, assumeYes, tty bool) error {
	noteUnjudged(s.next, s.unjudged)
	if err := refuseUnasked(s, assumeYes, tty); err != nil {
		return err
	}
	if s.installed {
		return confirmUpdate(s.next, s.old, in, assumeYes, tty, grantsArriveOn(s.next))
	}
	return confirmInstall(s.next, in, !assumeYes && tty)
}

func readManifest(path string) (PluginManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return PluginManifest{}, fmt.Errorf("failed to read %s: %w", path, err)
	}
	var m PluginManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return PluginManifest{}, fmt.Errorf("failed to parse plugin.json: %w", err)
	}
	if !validateID(m.ID) {
		return PluginManifest{}, fmt.Errorf("invalid plugin ID '%s' — must be lowercase letters, digits, and hyphens", m.ID)
	}
	return m, nil
}

func printInstallInfo(manifest PluginManifest, source ResolvedSource, tag string) {
	// Catalog tier
	tier := lookupCatalogTier(manifest.ID, source.Owner+"/"+source.Repo)
	if tier != "" {
		fmt.Printf("  Catalog: %s\n", tier)
	}

	// Conformance
	cs := fetchConformanceStatus(source, tag)
	fmt.Println(formatConformanceStatus(cs))

	// The consent summary already printed at the confirm moment before the
	// files landed; only the post-install facts print here.

}

// printConsentSummary prints what the plugin will be able to do: required and
// optional privileges, and the effects it will assert with the author-written
// user-visible copy. This is the disclosure half of install-time consent —
// granting stays in Settings, where the spawn gate holds unapproved plugins.
func printConsentSummary(manifest PluginManifest) {
	// One loop over the consent-axis registry — a new axis registers in
	// consentAxes and this disclosure carries it without edits here.
	for _, e := range installEntries(manifest) {
		fmt.Print(e.line)
	}
	if manifest.Consumes == nil {
		return
	}
	for _, e := range manifest.Consumes.Effects {
		names := e.AssertNames()
		if len(names) == 0 {
			continue
		}
		label := e.UserVisibleName
		if label == "" {
			label = strings.Join(names, ", ")
		}
		if e.UserVisibleDescription != "" {
			fmt.Printf("  Effects — %s: %s\n", label, e.UserVisibleDescription)
		} else {
			fmt.Printf("  Effects — %s\n", label)
		}
	}
}

// lookupCatalogTier names the catalog tier of the plugin being installed from
// repo (`owner/repo`), or "" when the catalog does not list it.
func lookupCatalogTier(pluginID, repo string) string {
	cat, err := fetchCatalog()
	if err != nil {
		return ""
	}
	return catalogTier(cat, pluginID, repo)
}

// catalogTier is lookupCatalogTier's rule against a fetched catalog. An entry
// counts only when BOTH its id and its source match: the id is whatever the
// fetched plugin.json says, so a repo anyone can create declaring
// `"id": "voice"` would otherwise be labelled First-party at the moment the
// person decides whether to install it. A different repo with a catalogued
// id gets no tier at all.
func catalogTier(cat catalog, pluginID, repo string) string {
	if repo == "" {
		return ""
	}
	want := normalizeSource(repo)
	for _, entry := range cat.Plugins {
		if entry.ID != pluginID || normalizeSource(entry.Source) != want {
			continue
		}
		switch entry.Tier {
		case "first-party":
			return "First-party"
		case "approved":
			return "Approved"
		case "community":
			return "Community"
		default:
			return entry.Tier
		}
	}
	return ""
}

func extractTarball(tarballPath, destDir string) error {
	f, err := os.Open(tarballPath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		target := filepath.Join(destDir, header.Name)
		// Prevent path traversal. filepath.Rel instead of a raw prefix
		// check: HasPrefix(Clean(target), Clean(destDir)) lets "../bevil"
		// escape /a/b into the sibling /a/bevil (prefix matches without a
		// separator boundary).
		rel, err := filepath.Rel(destDir, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("archive contains path traversal: %s", header.Name)
		}

		switch header.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(target), 0o755)
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(header.Mode))
			if err != nil {
				return err
			}
			io.Copy(out, tr)
			out.Close()
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("symlinks are not allowed in plugin archives: %s", header.Name)
		}
	}
	return nil
}

func findManifest(dir string) (string, error) {
	// Check root
	root := filepath.Join(dir, "plugin.json")
	if fileExists(root) {
		return root, nil
	}
	// Check one level deep
	var found []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			nested := filepath.Join(dir, entry.Name(), "plugin.json")
			if fileExists(nested) {
				found = append(found, nested)
			}
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no plugin.json found in extracted archive")
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("found %d plugin.json files in archive — expected exactly one", len(found))
	}
}

// setExecutable marks the plugin's program executable. `run` is a command
// line, not a path: when its first word is not a file here but one of its
// arguments is, the plugin is interpreted (`python3 main.py`) and there is
// nothing to chmod — and nothing to warn about.
func setExecutable(dir, runCmd string) {
	if !setExecutableFor(dir, runCmd, exeSuffix()) {
		program := strings.TrimPrefix(strings.Fields(runCmd)[0], "./")
		fmt.Fprintf(os.Stderr, "  WARN: '%s' not found in %s — has the plugin been built? (`branchkit-cli dev build`)\n", program, dir)
	}
}

// setExecutableFor is setExecutable for a given executable suffix, so a
// test on any OS holds the Windows rule. It reports whether the program was
// found. On Windows the built program is program+".exe": looking only for
// the bare name reported every correct Windows install as unbuilt.
func setExecutableFor(dir, runCmd, suffix string) bool {
	words := strings.Fields(runCmd)
	if len(words) == 0 {
		return true
	}
	program := strings.TrimPrefix(words[0], "./")
	if path := withExeSuffixFor(filepath.Join(dir, program), suffix); fileExists(path) {
		os.Chmod(path, 0o755)
		return true
	}
	for _, w := range words[1:] {
		if fileExists(filepath.Join(dir, strings.TrimPrefix(w, "./"))) {
			return true
		}
	}
	return false
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// catalogEntryForInstall is the catalog entry an install of parsed checks its
// registry counter-signature against: the one the caller resolved, else the
// entry naming the same repository (case-insensitive; any `@tag` dropped).
// nil when the repository is not catalogued or the catalog is unreachable,
// which leaves the install not registry-signed, never refused.
func catalogEntryForInstall(parsed ResolvedSource, given *catalogEntry) *catalogEntry {
	if given != nil {
		return given
	}
	return findCatalogEntryBySource(parsed.Owner + "/" + parsed.Repo)
}

// installCounterSig decides an install's registry_signed record. Only atop a
// verified author attestation, and only for a catalogued repository: the
// release the registry signed, with a valid counter-signature, is true; an
// absent counter-signature, or another release than the one signed, is false
// (not registry-signed); a forged listing — a signature that does not verify
// over the hash the entry records — is an error that refuses the install.
func installCounterSig(pub ed25519.PublicKey, catalog *catalogEntry, attestation *AuthorAttestation, manifestBytes []byte) (bool, error) {
	if catalog == nil || attestation == nil || !attestation.Verified {
		return false, nil
	}
	ok, err := verifyCatalogCounterSig(pub, *catalog, manifestBytes)
	if err != nil {
		return false, fmt.Errorf("registry counter-signature check failed: %w", err)
	}
	return ok, nil
}

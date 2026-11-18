package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// previewFormat is the shape of the install preview below. The app renders
// its consent panel from this JSON and may find this CLI on PATH rather than
// in its own bundle, so it checks the number and refuses to render a preview
// whose shape it does not know: a panel built from fields it cannot find
// would show no privileges and still offer Install. Raise it whenever a field
// the panel reads is renamed, removed or changes meaning (adding a field
// does not need it). 1 was the shape before `disclosures`, which carried no
// number; 2 marked grants with a `grant` flag and counted every added
// member as an expansion; 3 carries each member's `kind` (grant, scope or
// note) and each added member's own `expands`; 4 carries `consent_digest`,
// which the app requires and hands back as --expect-consent.
const previewFormat = 4

type previewResult struct {
	// PreviewFormat is previewFormat, so a reader can tell which shape it got.
	PreviewFormat int    `json:"preview_format"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	Version       string `json:"version"`
	Description   string `json:"description"`
	Author        string `json:"author"`
	// Disclosures is what the plugin asks for and declares, one entry per
	// consent axis it declares anything on, in registry order, then its
	// run command. Generated from consentAxes, so an axis added there
	// reaches the app's install panel without either side naming it: the
	// panel renders the axes it groups specially (privileges by risk) and
	// every other entry as the line it carries.
	Disclosures []previewDisclosure `json:"disclosures"`
	// Carried for the app, which alone knows what this computer refuses.
	Capabilities *capabilitiesDecl `json:"capabilities,omitempty"`
	Effects      []previewEffect   `json:"effects"`
	Conformance  string            `json:"conformance"`
	Tier         string            `json:"tier"`
	Blocklisted  bool              `json:"blocklisted"`
	BlockReason  string            `json:"block_reason,omitempty"`
	Source       string            `json:"source"`
	Tag          string            `json:"tag"`
	// ConsentDigest names exactly what this preview showed (consentDigest).
	// The app hands it back on confirm as --expect-consent, and the install
	// refuses a release whose manifest asks for anything else: the preview
	// reads plugin.json at the tag, the install the one inside the tarball,
	// and the two are different files.
	ConsentDigest string `json:"consent_digest"`
	// Judged: the running app answered how it will treat each request
	// (consent_judge.go). False is the safe view: nothing shown as the
	// plugin's own, every new grant as arriving on. Unjudged then says why
	// the app could not be asked, so the panel can tell the person what the
	// terminal is told (noteUnjudged). A reader that predates the field
	// sees neither and shows the same disclosures without the reason.
	Judged   bool   `json:"judged"`
	Unjudged string `json:"unjudged,omitempty"`
	// Update is present when this plugin is already installed: the consent
	// DIFF against the manifest the install would replace. The settings
	// panel renders this above the full summary — standing consent covers
	// everything unchanged.
	Update *previewUpdate `json:"update,omitempty"`
}

// previewDisclosure is one consent axis as the install panel shows it.
type previewDisclosure struct {
	Axis string `json:"axis"`
	// Items are the members, display-ready (a privilege's bare name).
	Items []string `json:"items"`
	// Text is the terminal's install line for the axis, unindented.
	Text string `json:"text"`
	// Kind is the axis's axisKind: "grant" (each item a switch on the
	// plugin's page after install), "scope" (enforced from the manifest
	// with no later prompt) or "note" (told; asks for nothing).
	Kind axisKind `json:"kind"`
}

// previewChange is one member an update adds or removes.
type previewChange struct {
	Axis string `json:"axis"`
	Item string `json:"item"`
	// Text is the terminal's update line for the member, without its
	// "+"/"-" marker.
	Text string   `json:"text"`
	Kind axisKind `json:"kind"`
	// Expands, on an added member only: it needs a fresh yes. False for a
	// note, and for a new grant that arrives off (GrantsArriveOn false on
	// an axis whose additions ask only when grants arrive on).
	Expands *bool `json:"expands,omitempty"`
}

// previewUpdate mirrors consentDiff for the settings panel, plus the
// installed version for the "v1 → v2" line.
type previewUpdate struct {
	InstalledVersion string          `json:"installed_version"`
	Added            []previewChange `json:"added"`
	Removed          []previewChange `json:"removed"`
	// Effects that are grants. Those the app judged the plugin's own (it
	// defines them) ask nothing and revoke nothing: they are note rows in
	// Added and Removed instead.
	AddedEffects   []previewEffect `json:"added_effects"`
	RemovedEffects []string        `json:"removed_effects"`
	RunChanged     bool            `json:"run_changed"`
	Expands        bool            `json:"expands"`
	// GrantsArriveOn: the app switches this plugin's new grants on without
	// asking (a plugin that ships with BranchKit). Otherwise each arrives
	// off on the plugin's page.
	GrantsArriveOn bool `json:"grants_arrive_on"`
}

// previewEffect is one consent unit of effects, carrying the author-written
// user-visible copy the install dialog renders.
type previewEffect struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Asserts     []string `json:"asserts"`
}

// installEntry is one line of the install disclosure: the terminal's
// line (printConsentSummary) and the panel's entry (previewDisclosures)
// are both made from it, so the two cannot say different things.
type installEntry struct {
	axis  string
	items []string // display-ready
	line  string   // the terminal's line, indented, with its newline
	kind  axisKind
}

// installEntries is the install disclosure, one entry per consent axis the
// plugin declares anything on, in registry order, then its run command.
// What the app judged the plugin's own on a grant axis (a read of its own
// blob) is an entry of its own, a note: no switch decides it.
func installEntries(m PluginManifest) []installEntry {
	var out []installEntry
	for _, ax := range consentAxes {
		var asked, own []string
		for _, v := range ax.extract(m) {
			if ax.kind == kindGrant && m.isOwn(ax.name, v) {
				own = append(own, ax.display(v))
			} else {
				asked = append(asked, ax.display(v))
			}
		}
		if len(asked) > 0 {
			out = append(out, installEntry{ax.name, asked, ax.summary(asked), ax.kind})
		}
		if len(own) > 0 {
			line := ownLine(fmt.Sprintf(ax.addFmt, strings.Join(own, ", ")))
			out = append(out, installEntry{ax.name, own, strings.Replace(line, "+ ", "", 1), kindNote})
		}
	}
	if line := runSummary(m); line != "" {
		out = append(out, installEntry{"run", []string{m.Run}, line, kindScope})
	}
	return out
}

// previewDisclosures is the install disclosure as data: the same entries,
// the same copy, as printConsentSummary.
func previewDisclosures(m PluginManifest) []previewDisclosure {
	out := []previewDisclosure{}
	for _, e := range installEntries(m) {
		out = append(out, previewDisclosure{
			Axis:  e.axis,
			Items: e.items,
			Text:  disclosureText(e.line),
			Kind:  e.kind,
		})
	}
	return out
}

func previewEffects(effects []EffectDeclaration) []previewEffect {
	out := []previewEffect{}
	for _, e := range effects {
		out = append(out, previewEffect{
			Name:        e.UserVisibleName,
			Description: e.UserVisibleDescription,
			Asserts:     e.AssertNames(),
		})
	}
	return out
}

// previewDiff is the update consent diff as data, from the same diff and
// the same copy as confirmUpdate. grantsOn as for confirmUpdate.
func previewDiff(oldM, newM PluginManifest, grantsOn bool) previewUpdate {
	d := diffConsent(oldM, newM)
	up := previewUpdate{
		InstalledVersion: oldM.Version,
		Added:            []previewChange{},
		Removed:          []previewChange{},
		AddedEffects:     previewEffects(d.AddedEffects),
		RemovedEffects:   emptyNotNil(d.RemovedEffects),
		RunChanged:       d.RunChanged,
		Expands:          d.expands(grantsOn),
		GrantsArriveOn:   grantsOn,
	}
	for _, ax := range consentAxes {
		for _, m := range d.axis(ax.name).Added {
			line, kind := fmt.Sprintf(ax.addFmt, ax.display(m)), ax.kind
			if d.ownAdded(ax, m) {
				line, kind = ownLine(line), kindNote
			}
			up.Added = append(up.Added, previewChange{
				Axis:    ax.name,
				Item:    ax.display(m),
				Text:    disclosureText(line),
				Kind:    kind,
				Expands: boolPtr(d.addedExpands(ax, m, grantsOn)),
			})
		}
		for _, m := range d.axis(ax.name).Removed {
			line, kind := fmt.Sprintf(ax.delFmt, ax.display(m)), ax.kind
			if d.ownRemoved(ax, m) {
				line, kind = ownLine(line), kindNote
			}
			up.Removed = append(up.Removed, previewChange{
				Axis: ax.name,
				Item: ax.display(m),
				Text: disclosureText(line),
				Kind: kind,
			})
		}
	}
	// The effects the app judged its own are told with the notes.
	for _, label := range d.OwnAddedEffects {
		up.Added = append(up.Added, ownEffectChange("+", label, boolPtr(false)))
	}
	for _, label := range d.OwnRemovedEffects {
		up.Removed = append(up.Removed, ownEffectChange("-", label, nil))
	}
	return up
}

// ownEffectChange is the row for an effect the app judged the plugin's own:
// a note, worded as the terminal words it.
func ownEffectChange(marker, label string, expands *bool) previewChange {
	return previewChange{
		Axis:    "effects",
		Item:    label,
		Text:    disclosureText(ownLine(fmt.Sprintf("  %s effect: %s\n", marker, label))),
		Kind:    kindNote,
		Expands: expands,
	}
}

// setJudged records whether the app's answer shaped this preview: m is the
// manifest the disclosures were built from, why the error judged or
// judgedUpdate returned with it.
func (r *previewResult) setJudged(m PluginManifest, why error) {
	r.Judged = m.judgement != nil
	r.Unjudged = ""
	if !r.Judged && why != nil {
		r.Unjudged = why.Error()
	}
}

func cmdPreview(source string) {
	if isShortName(source) {
		resolved, err := resolveShortName(source)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		source = resolved
	}

	parsed, err := parseGitHubSource(source)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	tag := parsed.Version
	if tag == "" {
		t, err := fetchLatestTag(parsed)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		tag = t
	}

	manifest, err := fetchManifestFromRepo(parsed, tag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	repo := parsed.Owner + "/" + parsed.Repo
	// What the app will do with each request, asked of the running app; the
	// safe view when it cannot be asked (consent_judge.go). The install that
	// follows asks the same question of the same manifest, so its consent
	// digest matches this one.
	old, installed, _ := approvedManifest(manifest.ID, filepath.Join(userPluginsDir(), manifest.ID))
	var unjudged error
	if installed {
		manifest, old, unjudged = judgedUpdate(manifest, old, repo)
	} else {
		manifest, unjudged = judged(manifest, repo)
	}

	// Check blocklist
	bl := fetchBlocklist()
	var blocklisted bool
	var blockReason string
	if bl != nil {
		for _, entry := range bl.Blocked {
			if matchesBlockedSource(source, entry.Source) {
				blocklisted = true
				blockReason = entry.Reason
				break
			}
		}
	}

	// Check conformance
	cs := fetchConformanceStatus(parsed, tag)

	// Check catalog tier: this repo's entry, never another repo's that
	// shares the manifest's id.
	tier := lookupCatalogTier(manifest.ID, repo)

	result := previewResult{
		PreviewFormat: previewFormat,
		ID:            manifest.ID,
		Name:          manifest.Name,
		Version:       manifest.Version,
		Description:   manifest.Description,
		Author:        manifest.Author,
		Disclosures:   previewDisclosures(manifest),
		Effects:       previewEffects(manifestEffects(manifest)),
		Conformance:   cs.Status,
		Tier:          tier,
		Blocklisted:   blocklisted,
		BlockReason:   blockReason,
		Source:        source,
		Tag:           tag,
		Capabilities:  manifest.Requires.Capabilities,
		ConsentDigest: consentDigest(manifest),
	}
	result.setJudged(manifest, unjudged)

	// Already installed → attach the consent diff, same basis as the
	// install path's confirmUpdate: the manifest the person approved for
	// the copy at the swap target (approvedManifest).
	if installed {
		up := previewDiff(old, manifest, grantsArriveOn(manifest))
		result.Update = &up
	}

	data, _ := json.Marshal(result)
	fmt.Println(string(data))
}

// consentDigest is a digest of everything the consent panel shows for a
// manifest: its id, every disclosure (generated from consentAxes, so a new
// axis is covered without naming it here), its effects and its required
// capabilities. Two manifests that would show the same panel share it,
// whatever their formatting.
func consentDigest(m PluginManifest) string {
	shown := struct {
		ID           string              `json:"id"`
		Disclosures  []previewDisclosure `json:"disclosures"`
		Effects      []previewEffect     `json:"effects"`
		Capabilities *capabilitiesDecl   `json:"capabilities,omitempty"`
	}{m.ID, previewDisclosures(m), previewEffects(manifestEffects(m)), m.Requires.Capabilities}
	data, _ := json.Marshal(shown)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// checkExpectedConsent refuses a manifest whose consent panel differs from
// the one the person reviewed. expected "" means no preview preceded this
// install (the terminal, which asks from this manifest itself).
func checkExpectedConsent(m PluginManifest, expected string) error {
	if expected == "" || consentDigest(m) == expected {
		return nil
	}
	return fmt.Errorf("this release of %s asks for something its preview did not show; nothing was installed. Open it again to review what it asks for now", m.Name)
}

// checkExpectedConsentAt holds a folder (a local install, or a clone about
// to be built) to --expect-consent: its plugin.json, judged as an install
// from source would be, must show the panel the digest names. The flag is
// accepted for every install, so every install path checks it; one that did
// not would install something the caller never reviewed while appearing to
// honour the request. what names the folder in the refusal. A no-op when
// the flag was not passed.
func checkExpectedConsentAt(dir, source, what string) error {
	if installExpectConsent == "" {
		return nil
	}
	manifestPath, err := findManifest(dir)
	if err != nil {
		return err
	}
	manifest, err := readManifest(manifestPath)
	if err != nil {
		return err
	}
	return checkExpectedConsentOf(judgeInstall(manifest, source).next, what)
}

// checkExpectedConsentOf is the comparison for a manifest that did not come
// from a release: the refusal names what was read instead.
func checkExpectedConsentOf(m PluginManifest, what string) error {
	if installExpectConsent == "" || consentDigest(m) == installExpectConsent {
		return nil
	}
	return fmt.Errorf("%s asks for something other than what --expect-consent names; nothing was installed", fmt.Sprintf(what, m.Name))
}

func boolPtr(b bool) *bool { return &b }

func emptyNotNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func fetchManifestFromRepo(source ResolvedSource, tag string) (PluginManifest, error) {
	url := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/plugin.json",
		source.Owner, source.Repo, tag)

	client := &http.Client{Timeout: 15 * time.Second}
	req, err := newGitHubRequest(url)
	if err != nil {
		return PluginManifest{}, err
	}

	resp, err := githubDo(client, req)
	if err != nil {
		return PluginManifest{}, fmt.Errorf("failed to fetch manifest: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 404 {
		return PluginManifest{}, fmt.Errorf("no plugin.json found at %s/%s@%s", source.Owner, source.Repo, tag)
	}
	if resp.StatusCode >= 300 {
		return PluginManifest{}, fmt.Errorf("GitHub returned %d fetching manifest", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
	if err != nil {
		return PluginManifest{}, fmt.Errorf("failed to read manifest: %w", err)
	}

	var m PluginManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return PluginManifest{}, fmt.Errorf("invalid plugin.json: %w", err)
	}
	return m, nil
}

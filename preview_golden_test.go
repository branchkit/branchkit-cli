package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// goldenPreviewPath is the install preview this CLI writes for a manifest
// that declares something on every consent axis. The app's install panel
// renders this same file in its own tests, so the wire between the two is
// checked from both ends: change what the preview carries and this test
// fails until the file is regenerated, and the app's test then renders the
// regenerated file.
//
// Regenerate: UPDATE_GOLDEN=1 go test -run TestPreviewGolden .
const goldenPreviewPath = "testdata/install_preview.golden.json"

// goldenUnjudgedPreviewPath is the same preview when the app could not be
// asked: the safe view, saying so and why.
const goldenUnjudgedPreviewPath = "testdata/install_preview_unjudged.golden.json"

const goldenOldManifest = `{
	"id": "golden", "name": "Golden", "version": "1.0.0",
	"run": "./golden-plugin",
	"requires": {
		"privileges": ["screenshot"],
		"network": {"hosts": ["old.example"]}
	},
	"consumes": {
		"writes": ["notes"],
		"events": [{"pattern": "tempo.**", "source": "metronome"}]
	}
}`

const goldenNewManifest = `{
	"id": "golden", "name": "Golden", "version": "2.0.0",
	"description": "Declares something on every consent axis.",
	"author": "Example",
	"run": "./golden-plugin --v2",
	"requires": {
		"privileges": ["windows", "shell"],
		"optional_privileges": ["clipboard"],
		"network": {"hosts": ["api.example"], "requestable": true},
		"sockets": {"listen": [{"id": "extension"}]},
		"dbus": {"methods": ["session:org.example.App/org.example.App.Ping"]},
		"wmi": {"classes": ["root/cimv2/Win32_Battery"]},
		"protected_reads": ["password_managers"],
		"preferences": {"read": ["defaults:com.example.reader"], "write": ["defaults:com.example.writer"]},
		"devices": {"hid": ["046d:c52b"], "ble": ["fff0"]},
		"runtimes": ["python"],
		"resources": {"memory_mb": 2048},
		"interrupts": true,
		"capabilities": {"uses": ["speech.say", "native.dbus_call"], "required": ["speech.say"]},
		"reasons": {
			"privilege:shell": "To run the converter you pointed it at.",
			"dispatch:tiling": "So a button can move the window you named."
		}
	},
	"provides": {
		"artifacts": {
			"ocr-model": {"size_bytes": 52428800, "parts": [{"kind": "hf_files", "repo": "example/ocr", "revision": "0123456789abcdef0123456789abcdef01234567", "files": ["model.onnx"]}]},
			"dictionary": {"size_bytes": 2097152, "platform": "macos", "parts": [{"kind": "http_file", "url": "https://dl.example.com/dict.bin", "sha256": "00"}]}
		},
		"collections": {"golden_notes": {}},
		"blobs": {"frames": {"max_bytes": 1048576, "on_full": "evict_oldest"}},
		"stages": {"ocr": {}, "stt": {"binary": "bin/stt-engine", "resources": {"memory_mb": 4096}}},
		"native_messaging": {
			"host_name": "com.example.golden",
			"chrome_extension_ids": ["abcdefghijklmnopabcdefghijklmnop"],
			"firefox_extension_ids": ["golden@example.com"]
		}
	},
	"consumes": {
		"blobs": ["camera/frames"],
		"events": [
			{"pattern": "_platform.window.**"},
			{"pattern": "golden.*"},
			{"pattern": "tempo.**"},
			{"pattern": "voice.*", "source": "voice"}
		],
		"dispatch": ["tiling"],
		"collections": [{"name": "apps", "fields": ["name"]}, "golden_notes"],
		"writes": ["snippets", "golden_notes"],
		"effects": [{
			"asserts": ["suppress_notifications"],
			"user_visible_name": "Focus",
			"user_visible_description": "Mutes notifications while active."
		}]
	}
}`

// goldenJudgement is the app's answer for the golden manifests, as a
// community plugin's: which subscriptions reach it with no switch, which
// collection, blob read and effect are its own.
func goldenJudgement(m PluginManifest) PluginManifest {
	return withJudgement(m, false,
		answered("events", "tempo.**", kindGrant),
		answered("events", "tempo.**:metronome", kindGrant),
		answered("events", "voice.*:voice", kindGrant),
		answered("always_events", "_platform.window.**", kindScope),
		answered("always_events", "golden.*", kindScope),
		answered("collection_reads", "apps", kindGrant),
		answered("collection_writes", "snippets", kindGrant),
		answered("collection_writes", "notes", kindGrant),
		answered("own_collections", "golden_notes", kindNote),
		answered("blobs", "camera/frames", kindGrant),
		answered("effects", "suppress_notifications", kindGrant))
}

func TestPreviewGolden(t *testing.T) {
	oldM := goldenJudgement(parseManifest(t, goldenOldManifest))
	newM := goldenJudgement(parseManifest(t, goldenNewManifest))
	result := goldenPreview(oldM, newM, nil)
	if !result.Judged || result.Unjudged != "" {
		t.Errorf("the app answered, yet judged=%v unjudged=%q", result.Judged, result.Unjudged)
	}

	// The fixture must exercise every axis, or an axis added later could
	// travel untested.
	seen := map[string]bool{}
	for _, d := range result.Disclosures {
		seen[d.Axis] = true
	}
	for _, ax := range consentAxes {
		if !seen[ax.name] {
			t.Errorf("the golden manifest declares nothing on axis %q — add it so the app's panel test renders it", ax.name)
		}
	}
	if !seen["run"] {
		t.Error("the golden manifest has no run command")
	}

	compareGolden(t, goldenPreviewPath, result)
}

// The app could not be asked: the preview is the safe view (no collection
// the plugin's own, every new grant arriving on) and says so, with the
// reason, so the install panel can tell the person why.
func TestPreviewGoldenWhenTheAppCouldNotBeAsked(t *testing.T) {
	why := errors.New("the app answered 413: manifest too large to judge")
	result := goldenPreview(parseManifest(t, goldenOldManifest), parseManifest(t, goldenNewManifest), why)
	if result.Judged || result.Unjudged != why.Error() {
		t.Errorf("unasked, yet judged=%v unjudged=%q", result.Judged, result.Unjudged)
	}
	if !result.Update.GrantsArriveOn {
		t.Error("unasked, grants count as arriving on")
	}
	for _, d := range result.Disclosures {
		if d.Axis == "own_collections" || d.Axis == "always_events" {
			t.Errorf("unasked, nothing is the plugin's own, yet axis %q is disclosed", d.Axis)
		}
	}
	compareGolden(t, goldenUnjudgedPreviewPath, result)
}

// goldenPreview builds the preview cmdPreview prints for an update from
// oldM to newM; why is what judging them returned.
func goldenPreview(oldM, newM PluginManifest, why error) previewResult {
	up := previewDiff(oldM, newM, grantsArriveOn(newM))
	result := previewResult{
		PreviewFormat: previewFormat,
		ID:            newM.ID,
		Name:          newM.Name,
		Version:       newM.Version,
		Description:   newM.Description,
		Author:        newM.Author,
		Disclosures:   previewDisclosures(newM),
		Capabilities:  newM.Requires.Capabilities,
		Effects:       previewEffects(manifestEffects(newM)),
		Conformance:   "passed",
		Tier:          "community",
		Source:        "github.com/example/golden",
		Tag:           "v2.0.0",
		ConsentDigest: consentDigest(newM),
		Update:        &up,
	}
	result.setJudged(newM, why)
	return result
}

func compareGolden(t *testing.T, path string, result previewResult) {
	t.Helper()
	got, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v — regenerate with UPDATE_GOLDEN=1 go test -run TestPreviewGolden .", err)
	}
	if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), got) {
		t.Fatalf("the install preview no longer matches %s — if the change is meant, regenerate with UPDATE_GOLDEN=1 go test -run TestPreviewGolden . and check the app's panel test still passes\n\ngot:\n%s", path, got)
	}
}

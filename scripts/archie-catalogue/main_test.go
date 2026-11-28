package main

import (
	"encoding/json"
	"testing"

	"go.yaml.in/yaml/v3"
)

const manifest = `
version: 0.1.2
settings:
  - key: hosts
    label: Hosts
    example: '[{"name": "web-1"}]'
releases:
  - version: 0.1.2
    released: "2026-11-27"
    min_archie: 1.64.0
    changes:
      - kind: fixed
        text: "The hosts setting is accepted."
  - version: 0.1.1
    released: "2026-11-20"
    changes:
      - kind: added
        text: "Lists hosts."
`

// The catalogue's release fields are a contract archie-core reads: this
// guards their JSON names, the date format, and that a previously published
// version is annotated as well as the one being built.
func TestReleaseFieldsReachCatalogue(t *testing.T) {
	var desc descriptor
	if err := yaml.Unmarshal([]byte(manifest), &desc); err != nil {
		t.Fatal(err)
	}
	if err := desc.validate(); err != nil {
		t.Fatal(err)
	}
	versions := []version{{Version: "0.1.1"}, {Version: "0.1.2", Settings: desc.Settings}}
	for i := range versions {
		desc.annotate(&versions[i])
	}
	raw, err := json.Marshal(versions)
	if err != nil {
		t.Fatal(err)
	}
	var got []struct {
		Version   string `json:"version"`
		Released  string `json:"released"`
		MinArchie string `json:"min_archie"`
		Changes   []struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		} `json:"changes"`
		Settings []struct {
			Example string `json:"example"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got[0].Released != "2026-11-20" || got[0].MinArchie != "" || len(got[0].Changes) != 1 || got[0].Changes[0].Kind != "added" {
		t.Errorf("published version 0.1.1 = %+v", got[0])
	}
	if got[1].Released != "2026-11-27" || got[1].MinArchie != "1.64.0" || got[1].Changes[0].Text != "The hosts setting is accepted." {
		t.Errorf("version 0.1.2 = %+v", got[1])
	}
	if got[1].Settings[0].Example != `[{"name": "web-1"}]` {
		t.Errorf("setting example = %q", got[1].Settings[0].Example)
	}
}

// A history the dashboard cannot show fails the build instead of publishing.
func TestValidateRejectsBadReleases(t *testing.T) {
	cases := map[string]descriptor{
		"unknown kind": {Releases: []release{{Version: "1.0.0", Changes: []change{{Kind: "improved", Text: "x"}}}}},
		"empty text":   {Releases: []release{{Version: "1.0.0", Changes: []change{{Kind: "fixed"}}}}},
		"bad date":     {Releases: []release{{Version: "1.0.0", Released: "27/11/2026"}}},
		"duplicate":    {Releases: []release{{Version: "1.0.0"}, {Version: "1.0.0"}}},
	}
	for name, d := range cases {
		if err := d.validate(); err == nil {
			t.Errorf("%s: validate accepted it", name)
		}
	}
	if err := (descriptor{}).validate(); err != nil {
		t.Errorf("no history is valid: %v", err)
	}
}

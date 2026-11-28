// Command archie-catalogue builds the extension catalogue the archie binary
// installs from: a directory holding catalogue.json, its signature
// catalogue.json.sig, and each extension binary under artifacts/. Serve the
// directory over https, or mount it on the host and give archie its path.
//
//	ARCHIPELAGO_CATALOGUE_KEY=<base64 ed25519 seed> archie-catalogue <dir>
//
// Every connector, guard and secret engine with a package.yaml is built at the
// version it declares. Versions already in the directory's catalogue stay
// listed, so an instance can pin or roll back to them. The releases list in
// package.yaml supplies each version's release date, change notes and
// minimum archie release, and is applied to every listed version. A version is
// immutable: a binary that differs from the one published under the same
// version is refused, and the package.yaml version must be raised instead.
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// surfaces maps a package directory to the extension contract it serves.
var surfaces = map[string]string{
	"connectors":     "connector",
	"guards":         "guard",
	"secret-engines": "secretengine",
}

// descriptor is the part of package.yaml the catalogue reads.
type descriptor struct {
	DisplayName string    `yaml:"displayName"`
	Description string    `yaml:"description"`
	Version     string    `yaml:"version"`
	Grants      grants    `yaml:"grants"`
	Settings    []setting `yaml:"settings"`
	// Releases is the per-version history, newest first. The current Version
	// needs no entry, but gets no release notes without one.
	Releases []release `yaml:"releases"`
}

// release is what an operator reads before moving to a version.
type release struct {
	Version string `yaml:"version"`
	// Released is the day the version was published, YYYY-MM-DD.
	Released string `yaml:"released"`
	// MinArchie is the lowest archie release the version runs on. Empty means
	// any.
	MinArchie string   `yaml:"min_archie"`
	Changes   []change `yaml:"changes"`
}

type change struct {
	Kind string `yaml:"kind" json:"kind"`
	Text string `yaml:"text" json:"text"`
}

var changeKinds = []string{"added", "changed", "fixed", "security", "removed"}

// validate rejects a history the dashboard could not show: an unknown change
// kind, a malformed date, or two entries for one version.
func (d descriptor) validate() error {
	seen := map[string]bool{}
	for _, r := range d.Releases {
		if r.Version == "" || seen[r.Version] {
			return fmt.Errorf("releases: version %q is empty or listed twice", r.Version)
		}
		seen[r.Version] = true
		if _, err := time.Parse(time.DateOnly, r.Released); r.Released != "" && err != nil {
			return fmt.Errorf("release %s: released %q is not YYYY-MM-DD", r.Version, r.Released)
		}
		for _, c := range r.Changes {
			if !slices.Contains(changeKinds, c.Kind) || strings.TrimSpace(c.Text) == "" {
				return fmt.Errorf("release %s: change %q needs kind one of %s and a text", r.Version, c.Kind, strings.Join(changeKinds, ", "))
			}
		}
	}
	return nil
}

type grants struct {
	Egress      []string `yaml:"egress" json:"egress"`
	Env         []string `yaml:"env" json:"env"`
	Credentials []string `yaml:"credentials" json:"credentials"`
}

type setting struct {
	Key         string   `yaml:"key" json:"key"`
	Label       string   `yaml:"label" json:"label"`
	Description string   `yaml:"description" json:"description,omitempty"`
	Secret      bool     `yaml:"secret" json:"secret,omitempty"`
	Required    bool     `yaml:"required" json:"required,omitempty"`
	Type        string   `yaml:"type" json:"type,omitempty"`
	Options     []string `yaml:"options" json:"options,omitempty"`
	Example     string   `yaml:"example" json:"example,omitempty"`
}

type document struct {
	IssuedAt   time.Time `json:"issued_at"`
	Extensions []entry   `json:"extensions"`
}

type entry struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"display_name"`
	Description string    `json:"description"`
	Contract    string    `json:"contract"`
	Versions    []version `json:"versions"`
}

type version struct {
	Version   string    `json:"version"`
	Artifact  string    `json:"artifact"`
	Digest    string    `json:"digest"`
	Grants    grants    `json:"grants"`
	Settings  []setting `json:"settings,omitempty"`
	Released  string    `json:"released,omitempty"`
	Changes   []change  `json:"changes,omitempty"`
	MinArchie string    `json:"min_archie,omitempty"`
}

// annotate sets the release notes the history holds for v.
func (d descriptor) annotate(v *version) {
	for _, r := range d.Releases {
		if r.Version == v.Version {
			v.Released, v.Changes, v.MinArchie = r.Released, r.Changes, r.MinArchie
		}
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "archie-catalogue:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: archie-catalogue <dir>")
	}
	out := args[0]
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv("ARCHIPELAGO_CATALOGUE_KEY")))
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New("ARCHIPELAGO_CATALOGUE_KEY must be a base64 ed25519 seed")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	doc, err := readDocument(filepath.Join(out, "catalogue.json"))
	if err != nil {
		return err
	}
	for surface, contract := range surfaces {
		dirs, err := filepath.Glob(filepath.Join(root, surface, "*", "package.yaml"))
		if err != nil {
			return err
		}
		for _, d := range dirs {
			if err := add(&doc, root, out, filepath.Dir(d), contract); err != nil {
				return err
			}
		}
	}
	slices.SortFunc(doc.Extensions, func(a, b entry) int { return strings.Compare(a.Name, b.Name) })
	key := ed25519.NewKeyFromSeed(seed)
	body, sig, err := sign(doc, key, time.Now())
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "catalogue.json"), body, 0o644); err != nil { //nolint:gosec // the catalogue is published
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "catalogue.json.sig"), sig, 0o644); err != nil { //nolint:gosec // the signature is published
		return err
	}
	public, ok := key.Public().(ed25519.PublicKey)
	if !ok {
		return errors.New("derive the public key")
	}
	fmt.Printf("wrote %d extensions; public key %s\n", len(doc.Extensions), base64.StdEncoding.EncodeToString(public))
	return nil
}

func readDocument(path string) (document, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the operator names the output directory
	if errors.Is(err, fs.ErrNotExist) {
		return document{}, nil
	}
	if err != nil {
		return document{}, err
	}
	var doc document
	if err := json.Unmarshal(raw, &doc); err != nil {
		return document{}, fmt.Errorf("%s: %w", path, err)
	}
	return doc, nil
}

// add builds one extension at the version its package.yaml declares and lists
// that version, keeping the versions already listed.
func add(doc *document, root, out, dir, contract string) error {
	raw, err := os.ReadFile(filepath.Join(dir, "package.yaml")) //nolint:gosec // a path under the repository
	if err != nil {
		return err
	}
	var desc descriptor
	if err := yaml.Unmarshal(raw, &desc); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	name := filepath.Base(dir)
	if desc.Version == "" {
		return fmt.Errorf("%s: package.yaml has no version", name)
	}
	if err := desc.validate(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	rel := filepath.Join("artifacts", name, desc.Version, name)
	bin, digest, err := build(root, dir)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	i := slices.IndexFunc(doc.Extensions, func(e entry) bool { return e.Name == name })
	if i < 0 {
		doc.Extensions = append(doc.Extensions, entry{Name: name})
		i = len(doc.Extensions) - 1
	}
	e := &doc.Extensions[i]
	e.DisplayName, e.Description, e.Contract = desc.DisplayName, desc.Description, contract
	v := version{Version: desc.Version, Artifact: filepath.ToSlash(rel), Digest: digest, Grants: desc.Grants, Settings: desc.Settings}
	desc.annotate(&v)
	j := slices.IndexFunc(e.Versions, func(v version) bool { return v.Version == desc.Version })
	switch {
	case j >= 0 && e.Versions[j].Digest != digest:
		return fmt.Errorf("%s %s is already published with a different binary; raise its version", name, desc.Version)
	case j >= 0:
		e.Versions[j] = v
	default:
		e.Versions = append(e.Versions, v)
	}
	// Versions published earlier keep their binaries but pick up notes added
	// to the history since.
	for k := range e.Versions {
		desc.annotate(&e.Versions[k])
	}
	dest := filepath.Join(out, rel)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // the artifacts are published
		return err
	}
	return os.WriteFile(dest, bin, 0o755) //nolint:gosec // the published binary must be executable
}

// build compiles the extension in dir as a static linux/amd64 binary and
// returns it with its hex SHA-256.
func build(root, dir string) ([]byte, string, error) {
	tmp, err := os.CreateTemp("", "archie-catalogue-*")
	if err != nil {
		return nil, "", err
	}
	_ = tmp.Close()
	defer func() { _ = os.Remove(tmp.Name()) }()
	pkg := "./" + filepath.ToSlash(strings.TrimPrefix(dir, root+string(filepath.Separator)))
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", tmp.Name(), pkg) //nolint:gosec // a package path under the repository
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, "", fmt.Errorf("build: %w", err)
	}
	bin, err := os.ReadFile(tmp.Name())
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(bin)
	return bin, hex.EncodeToString(sum[:]), nil
}

// sign stamps the document with its issue time and returns its bytes and the
// base64 Ed25519 signature over exactly those bytes. archie refuses a
// catalogue issued before the newest it has accepted, so every build carries a
// fresh stamp.
func sign(doc document, key ed25519.PrivateKey, now time.Time) (body, sig []byte, err error) {
	doc.IssuedAt = now.UTC().Truncate(time.Second)
	if body, err = json.Marshal(doc); err != nil {
		return nil, nil, err
	}
	return body, []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, body))), nil
}

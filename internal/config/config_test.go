package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestYAMLAndJSONAgree pins that the format is an implementation detail of one
// schema.
//
// YAML is the default because a config is read and edited by people far more
// often than by programs, and the allowlists are worthless without their
// reasons written beside them. But a repo with an existing JSON config should
// not be forced to convert, so both must produce an identical Config. Routing
// YAML through JSON is what guarantees that: one set of struct tags governs
// both, and they cannot drift.
func TestYAMLAndJSONAgree(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	y := write("c.yaml", `
kb_dir: docs/kb
prod_roots: [src, cmd]
prod_extensions: [.go]
article_types: {arch: arch}
not_repo_paths:
  s3://bucket/key: an object store key, not a repo file
adapters:
  - name: go
    extensions: [.go]
    pattern: '"example\.com/m/([^"]+)"'
    strategy: package
    resolve: ["$1"]
`)
	j := write("c.json", `{
  "kb_dir": "docs/kb",
  "prod_roots": ["src", "cmd"],
  "prod_extensions": [".go"],
  "article_types": {"arch": "arch"},
  "not_repo_paths": {"s3://bucket/key": "an object store key, not a repo file"},
  "adapters": [{"name":"go","extensions":[".go"],"pattern":"\"example\\.com/m/([^\"]+)\"","strategy":"package","resolve":["$1"]}]
}`)

	fromYAML, err := Load(y)
	if err != nil {
		t.Fatal(err)
	}
	fromJSON, err := Load(j)
	if err != nil {
		t.Fatal(err)
	}
	// Compiled regexps are unexported pointers and will never be equal;
	// compare the fields that came from the file.
	if !reflect.DeepEqual(fromYAML.ProdRoots, fromJSON.ProdRoots) ||
		!reflect.DeepEqual(fromYAML.NotRepoPaths, fromJSON.NotRepoPaths) ||
		fromYAML.Adapters[0].Pattern != fromJSON.Adapters[0].Pattern ||
		fromYAML.Adapters[0].Strategy != fromJSON.Adapters[0].Strategy {
		t.Errorf("the two formats produced different configs:\n  yaml: %+v\n  json: %+v",
			fromYAML, fromJSON)
	}
}

// TestUnknownKeysRejectedInYAML pins that the strictness survives the format
// change. A typo'd key is the failure this exists for: `cover:` instead of
// `covers:` silently owns nothing.
func TestUnknownKeysRejectedInYAML(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte("prod_roots: [src]\nprod_extension: [.go]\n"), 0o644)
	_, err := Load(p)
	if err == nil {
		t.Fatal("a misspelled key was accepted")
	}
	if !strings.Contains(err.Error(), "prod_extension") {
		t.Errorf("the error does not name the offending key: %v", err)
	}
}

// TestDiscoverRefusesAmbiguity pins that two configs is an error, not a
// precedence rule.
//
// Two configs in a repo means one is stale. Silently preferring either is how
// an edit lands in the file nobody is reading, which is the same failure the
// ambiguous-path rule exists to prevent.
func TestDiscoverRefusesAmbiguity(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(wd)
	os.MkdirAll(".kb", 0o755)

	if _, err := Discover(); !os.IsNotExist(err) {
		t.Errorf("with no config, want ErrNotExist, got %v", err)
	}

	os.WriteFile(".kb/config.yaml", []byte("prod_roots: [src]\n"), 0o644)
	got, err := Discover()
	if err != nil || got != ".kb/config.yaml" {
		t.Fatalf("Discover() = %q, %v; want .kb/config.yaml", got, err)
	}

	os.WriteFile(".kb/config.json", []byte(`{"prod_roots":["src"]}`), 0o644)
	if _, err := Discover(); err == nil {
		t.Error("two configs were accepted; one of them is stale and nothing said so")
	} else if !strings.Contains(err.Error(), "config.json") {
		t.Errorf("the error does not name both files: %v", err)
	}
}

// TestExcludeDirsRejectsTheSubstringSpelling pins that a slash is an error.
//
// The field took SUBSTRINGS, and its default list carried both "vendor/" and
// "/vendor/" to cover the root and the nested case — the segment rule
// hand-rolled, and wrong: the unanchored spelling also matched
// `src/myvendor/x.go`, dropping real source out of the inventory so that no
// gate ever asked anyone to document it.
//
// Every config written against the old field spells these with a slash, and a
// slash matches no segment. Accepting it would silently un-exclude a vendored
// tree, which surfaces as thousands of new orphans and reads as a bug in the
// ratchet rather than as the config change it is.
func TestExcludeDirsRejectsTheSubstringSpelling(t *testing.T) {
	for _, bad := range []string{"vendor/", "/vendor/", "**/vendor/**", ""} {
		p := filepath.Join(t.TempDir(), "c.yaml")
		body := fmt.Sprintf("prod_roots: [src]\nprod_extensions: [.go]\n"+
			"exclude_dirs: [%q]\n", bad)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(p)
		if err == nil {
			t.Errorf("exclude_dirs[%q] was accepted; it matches no path "+
				"segment, so the exclusion silently does nothing", bad)
			continue
		}
		if !strings.Contains(err.Error(), "exclude_dirs") {
			t.Errorf("the error for %q does not name the field: %v", bad, err)
		}
	}
}

// TestFreshIgnore pins fresh_ignore: capturing groups are blanked, a pattern
// without groups blanks its whole match, and every entry needs a reason.
func TestFreshIgnore(t *testing.T) {
	load := func(body string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "c.yaml")
		if err := os.WriteFile(p, []byte("prod_roots: [src]\nprod_extensions: [.yaml]\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}

	cfg, err := load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FreshNormalizer() != nil {
		t.Fatal("no fresh_ignore must mean no normalizer, so hashes are unchanged for every repo not using it")
	}

	cfg, err = load(`fresh_ignore:
  - pattern: '^\s*-?\s*image:\s*["'']?(?:[^\s"''@]+/)?[^\s"''/:@]+([:@][^\s"'']+)'
    reason: Renovate bumps image tags
  - pattern: '^\s*newTag:\s*(\S+)'
    reason: Renovate bumps kustomize tags
  - pattern: 'TODO'
    reason: whole-match form
`)
	if err != nil {
		t.Fatal(err)
	}
	norm := cfg.FreshNormalizer()
	for in, want := range map[string]string{
		"        image: jellyfin/jellyfin:12.4\n":            "        image: jellyfin/jellyfin\n",
		"  - image: mariadb:11.3":                            "  - image: mariadb",
		"image: ghcr.io/fabianvf/shim:v0.7.8@sha256:9c1d\n":  "image: ghcr.io/fabianvf/shim\n",
		"image: localhost:5000/team/app:1.0\n":               "image: localhost:5000/team/app\n",
		"image: \"docker.io/library/python:3.14.10-slim\"\n": "image: \"docker.io/library/python\"\n",
		"    newTag: 2026.12.06-3\n":                         "    newTag: \n",
		"name: jellyfin\n":                                   "name: jellyfin\n",
		"# TODO later\n":                                     "#  later\n",
	} {
		if got := string(norm([]byte(in))); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}
	// A changed image NAME must still be a change.
	if string(norm([]byte("image: a/b:1\n"))) == string(norm([]byte("image: a/c:1\n"))) {
		t.Error("a different image name normalized to the same text")
	}

	if _, err := load("fresh_ignore:\n  - pattern: 'x(y)'\n"); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Errorf("an entry with no reason was accepted: %v", err)
	}
	if _, err := load("fresh_ignore:\n  - pattern: '('\n    reason: broken\n"); err == nil || !strings.Contains(err.Error(), "fresh_ignore") {
		t.Errorf("an invalid pattern was accepted, or the error does not name the field: %v", err)
	}
}

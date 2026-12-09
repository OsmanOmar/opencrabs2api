package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadModelAliases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{"server_keys":["local-alias-test-key"],"models":{"aliases":{"claude-opencrabs":"deepseek-v4.1-flash"}}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.Models.Aliases["claude-opencrabs"] != "deepseek-v4.1-flash" {
		t.Fatal(c, err)
	}
}

func TestAliasValidation(t *testing.T) {
	for _, aliases := range []map[string]string{
		{"a": ""}, {" ": "deepseek"}, {"a": "a"}, {"a": "opencrabs/a"},
		{"a": "b", "b": "deepseek"}, {"a": "opencrabs/b", "b": "deepseek"},
		{"a": "b", "b": "a"}, {"a": "default"}, {"a": "opencrabs"}, {"a": "combo"},
		{"a": " deepseek"}, {"a": "deep\nseek"}, {strings.Repeat("x", 129): "deepseek"},
		{"a": "deep\x00seek"},
	} {
		if err := ValidateModelAliases(aliases); err == nil {
			t.Fatalf("accepted invalid aliases: %v", aliases)
		}
	}
	if err := ValidateModelAliases(map[string]string{"claude-opencrabs": "opencrabs/deepseek-v4.1-flash"}); err != nil {
		t.Fatal(err)
	}
}

func TestResolveConfiguredAndBuiltInNames(t *testing.T) {
	c := Defaults()
	c.Models.Aliases = map[string]string{"claude-opencrabs": "deepseek-v4.1-flash", "opencrabs/exact": "target-exact"}
	for _, tc := range []struct{ input, target, alias string }{
		{"", c.DefaultModel, ""}, {"default", c.DefaultModel, ""}, {"opencrabs", c.DefaultModel, ""},
		{"combo", c.DefaultModel, ""}, {"opencrabs/combo", c.DefaultModel, ""},
		{"opencrabs/real", "real", ""}, {"real", "real", ""},
		{"claude-opencrabs", c.DefaultModel, "claude-opencrabs"},
		{"opencrabs/claude-opencrabs", c.DefaultModel, "opencrabs/claude-opencrabs"},
		{"opencrabs/exact", "target-exact", "opencrabs/exact"},
	} {
		target, alias := c.ResolveModel(tc.input)
		if target != tc.target || alias != tc.alias {
			t.Fatalf("%q -> %q,%q", tc.input, target, alias)
		}
	}
	c.DefaultModel = "claude-opencrabs"
	if model, alias := c.ResolveModel(""); model != "deepseek-v4.1-flash" || alias != c.DefaultModel {
		t.Fatal(model, alias)
	}
	c.DefaultModel = "opencrabs/claude-opencrabs"
	if model, alias := c.ResolveModel("default"); model != "deepseek-v4.1-flash" || alias != c.DefaultModel {
		t.Fatal(model, alias)
	}
}

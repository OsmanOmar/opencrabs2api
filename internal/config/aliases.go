package config

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// ModelsConfig follows opencode2api's models.aliases configuration shape.
type ModelsConfig struct {
	Aliases map[string]string `json:"aliases,omitempty"`
	// CodexCatalogFile optionally points at a Codex ModelsResponse JSON file
	// ({"models":[{"slug": ...}, ...]}) served verbatim to Codex clients that
	// request GET /v1/models?client_version=..., so a gateway can host the
	// model catalog instead of each client keeping a local catalog file.
	// Relative paths resolve against the config directory. Empty disables
	// file serving and a minimal catalog is synthesized instead.
	CodexCatalogFile string `json:"codex_catalog_file,omitempty"`
}

var aliasName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

func NormalizeModelID(id string) string { return strings.TrimPrefix(id, "opencrabs/") }

// ResolveModel keeps the built-in names and lets explicit aliases take priority.
// Only custom aliases relabel responses; ordinary upstream IDs pass unchanged.
//
// "combo" is a built-in name since OpenCrabs 0.6.1 (#3203): it is the model id
// the official client sends on the Chat route, but the proxy still publishes
// deepseek-v4.1-flash as the /models alias and only that id is accepted on the
// Messages and Responses routes (live check 2026-12-09). It therefore resolves
// to DefaultModel like "default"/"opencrabs" instead of being forwarded bare.
func (c Config) ResolveModel(id string) (target, alias string) {
	if id == "" {
		id = c.DefaultModel
	}
	if dest, ok := c.Models.Aliases[id]; ok {
		return NormalizeModelID(dest), id
	}
	original := id
	id = NormalizeModelID(id)
	if dest, ok := c.Models.Aliases[id]; ok {
		return NormalizeModelID(dest), original
	}
	if id == "default" || id == "opencrabs" || id == "combo" {
		id = c.DefaultModel
		if dest, ok := c.Models.Aliases[id]; ok {
			return NormalizeModelID(dest), id
		}
		if dest, ok := c.Models.Aliases[NormalizeModelID(id)]; ok {
			return NormalizeModelID(dest), id
		}
	}
	return NormalizeModelID(id), ""
}

// Alias targets are real IDs, not other aliases or built-in default names.
// Do not validate discovery membership: the upstream catalog loads later.
func ValidateModelAliases(aliases map[string]string) error {
	keys := make([]string, 0, len(aliases))
	for key := range aliases {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		target := aliases[key]
		normalized := NormalizeModelID(target)
		if !aliasName.MatchString(key) {
			return fmt.Errorf("models.aliases %q must be 1-128 characters of letters, digits, dot, slash, dash or underscore", key)
		}
		if target == "" || strings.IndexFunc(target, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 || normalized == "" {
			return fmt.Errorf("models.aliases %q must name a non-empty model ID without whitespace or control characters", key)
		}
		if target == key || normalized == key {
			return fmt.Errorf("models.aliases %q must not point to itself", key)
		}
		if _, chained := aliases[target]; chained {
			return fmt.Errorf("models.aliases %q must target a real model, not another alias", key)
		}
		if _, chained := aliases[normalized]; chained {
			return fmt.Errorf("models.aliases %q must target a real model, not another alias", key)
		}
		if normalized == "default" || normalized == "opencrabs" || normalized == "combo" {
			return fmt.Errorf("models.aliases %q must target a real model, not a built-in default name", key)
		}
	}
	return nil
}

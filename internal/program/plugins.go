package program

import (
	"fmt"
	"slices"
	"strings"
)

// A plugin some people may read and others may not cannot be in an image
// or a shed everyone's sessions start from. A template names the
// repository that holds it instead, and each conversation fetches it as
// its person at the forge (GRF-2016): the forge says who may read it, and
// a conversation whose person may not runs without it.

// PluginSource is a plugin's repository, with its manifest at the top.
type PluginSource struct {
	// Repository is its path at the forge. It need not be one the program
	// reaches: the person's own sign-in is all that opens it.
	Repository string `yaml:"repository"`
	// Ref is the branch or tag it loads; empty is the default branch.
	Ref string `yaml:"ref"`
}

// Named is the source as a person reads it: its repository, and its ref
// where it names one.
func (s PluginSource) Named() string {
	if s.Ref == "" {
		return s.Repository
	}
	return s.Repository + " at " + s.Ref
}

// checkPlugins checks each source, and that no repository is named twice.
func checkPlugins(sources []PluginSource) error {
	seen := map[string]bool{}
	for _, s := range sources {
		at := strings.ToLower(s.Repository)
		switch {
		case !strings.Contains(at, "/") || strings.Trim(at, "/") != at || strings.ContainsAny(at, " \\:?#") || strings.Contains(at, ".."):
			return fmt.Errorf("plugins %q: a repository as the forge names it, such as acme/handbook", s.Repository)
		case strings.HasPrefix(s.Ref, "-") || strings.ContainsAny(s.Ref, " \\:?*[~^") || strings.Contains(s.Ref, ".."):
			return fmt.Errorf("plugins %s: ref %q is no branch or tag", s.Repository, s.Ref)
		case seen[at]:
			return fmt.Errorf("plugins %s: named twice", s.Repository)
		}
		seen[at] = true
	}
	return nil
}

// LoadsPlugin says the template's conversations load a plugin from the
// repository at repoPath.
func (t *Template) LoadsPlugin(repoPath string) bool {
	return slices.ContainsFunc(t.Plugins, func(s PluginSource) bool { return strings.EqualFold(s.Repository, strings.Trim(repoPath, "/")) })
}

// addPlugins is sources with upper's added: one upper names again takes
// upper's ref.
func addPlugins(sources, upper []PluginSource) []PluginSource {
	out := slices.Clone(sources)
	for _, s := range upper {
		if i := slices.IndexFunc(out, func(o PluginSource) bool { return strings.EqualFold(o.Repository, s.Repository) }); i >= 0 {
			out[i] = s
			continue
		}
		out = append(out, s)
	}
	return out
}

package desk

import (
	"gopkg.in/yaml.v3"
)

// A cluster a tool serves (program.Serve.Kubeconfig) is reached by kubectl
// and every client that reads a kubeconfig, as on a laptop: its context
// points at the tool's address on the gate, and its token is the
// session's secret, worth nothing past the gate (GRF-2009). kubectl sends
// no token to a server it reaches without TLS, as the gate is, so the
// gate knows its calls by the sandbox's bound address; a client that
// sends the token is known by it. Either way the gate lends the call the
// person's own pass.

// KubeContext is one cluster in a sandbox's kubeconfig: its context's
// name and the tool's address on the gate.
type KubeContext struct {
	Name, Server string
}

// kubeconfig is the kubeconfig that reaches each of contexts under the
// session's secret, the first the current one.
func kubeconfig(contexts []KubeContext, secret string) string {
	type named struct {
		Name    string         `yaml:"name"`
		Cluster map[string]any `yaml:"cluster,omitempty"`
		Context map[string]any `yaml:"context,omitempty"`
		User    map[string]any `yaml:"user,omitempty"`
	}
	config := struct {
		APIVersion     string  `yaml:"apiVersion"`
		Kind           string  `yaml:"kind"`
		CurrentContext string  `yaml:"current-context"`
		Clusters       []named `yaml:"clusters"`
		Contexts       []named `yaml:"contexts"`
		Users          []named `yaml:"users"`
	}{APIVersion: "v1", Kind: "Config", CurrentContext: contexts[0].Name}
	config.Users = []named{{Name: "graft-session", User: map[string]any{"token": secret}}}
	for _, c := range contexts {
		config.Clusters = append(config.Clusters, named{Name: c.Name, Cluster: map[string]any{"server": c.Server}})
		config.Contexts = append(config.Contexts, named{Name: c.Name, Context: map[string]any{"cluster": c.Name, "user": "graft-session"}})
	}
	// Strings and maps of strings always marshal.
	b, _ := yaml.Marshal(config)
	return string(b)
}

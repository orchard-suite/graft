package program

import (
	"fmt"
	"maps"
	"slices"
)

// Tenant is another tenant of the estate's sign-in provider: one a person
// signed in at home is let into as well. An agent identity gets passes only
// in the tenant it was made in, so each template that reaches this one has
// an identity of its own here. Dropping a tenant is dropping its entry and
// the shelf tools that name it.
type Tenant struct {
	// ID is the tenant's id at the sign-in provider.
	ID string `yaml:"id"`
	// Identities are the agent identities there, by template. A template
	// with none holds no tool of the tenant.
	Identities map[string]string `yaml:"identities"`
}

// checkTenants checks each other tenant by itself.
func (p *Program) checkTenants() error {
	ids := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(p.Tenants)) {
		t := p.Tenants[name]
		switch {
		case !slug.MatchString(name):
			return fmt.Errorf("tenants %q: a tenant's name, lowercase letters, digits, and -", name)
		case t.ID == "":
			return fmt.Errorf("tenants.%s: id is the tenant's id at the sign-in provider", name)
		case ids[t.ID] != "":
			return fmt.Errorf("tenants.%s: its id is %s's already", name, ids[t.ID])
		case len(t.Identities) == 0:
			return fmt.Errorf("tenants.%s: identities names the agent identity there of each template that reaches it", name)
		}
		for template, id := range t.Identities {
			if id == "" {
				return fmt.Errorf("tenants.%s.identities.%s names no agent identity", name, template)
			}
		}
		ids[t.ID] = name
	}
	return nil
}

// checkTenantAgents checks the templates the tenants name against those
// read: each is in the folder, set aside or not.
func (p *Program) checkTenantAgents(ts []*Template) error {
	for _, name := range slices.Sorted(maps.Keys(p.Tenants)) {
		for _, template := range slices.Sorted(maps.Keys(p.Tenants[name].Identities)) {
			if !slices.ContainsFunc(ts, func(t *Template) bool { return t.Name == template }) && !slices.ContainsFunc(p.Broken, func(b Broken) bool { return b.Name == template }) {
				return fmt.Errorf("tenants.%s.identities names %s, which is not a template in the program's folder", name, template)
			}
		}
	}
	return nil
}

// inTenants is shelf without each tool in a tenant the program file does
// not name, set aside with why.
func (p *Program) inTenants(shelf []ShelfTool) (kept []ShelfTool, aside []Broken) {
	for _, s := range shelf {
		if _, ok := p.Tenants[s.Tenant]; !ok && s.Tenant != "" {
			aside = append(aside, Broken{Name: s.ID, File: s.File, Why: fmt.Sprintf("tool %s: tenant %s is not one the program file's tenants names", s.ID, s.Tenant)})
			continue
		}
		kept = append(kept, s)
	}
	return kept, aside
}

// AgentIn is the agent identity t acts through in the tenant a tool names,
// or in the estate's own where it names none. False where t has none there.
func (p *Program) AgentIn(t *Template, tenant string) (string, bool) {
	id := t.Identity
	if tenant != "" {
		id = p.Tenants[tenant].Identities[t.Name]
	}
	return id, id != ""
}

// TenantNamed is the name of the tenant with id, or empty where it is none
// of the program's other tenants.
func (p *Program) TenantNamed(id string) string {
	for name, t := range p.Tenants {
		if t.ID == id {
			return name
		}
	}
	return ""
}

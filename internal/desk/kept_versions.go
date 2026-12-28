package desk

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
)

// keepVersion keeps a template as Graft declares it, by its version and
// the mark of what it reaches, so it can still run once a newer version
// waits to be vetted (ORY-2005 point 5).
func (d *Desk) keepVersion(ctx context.Context, t *program.Template) error {
	doc, err := json.Marshal(t)
	if err != nil {
		return fmt.Errorf("keep %s: %w", t.Key(), err)
	}
	return d.store.PutTemplateVersion(ctx, t.Name, t.Version, hub.Mark(t), doc, d.now())
}

// keptVersion is the copy of a template the catalog still serves while t
// waits: the version and mark a person released, or, where the catalog
// kept none, the newest Graft declared before t. Nil when Graft keeps no
// such copy.
func (d *Desk) keptVersion(ctx context.Context, t *program.Template, r *hub.Released) (*program.Template, error) {
	if r.Known {
		return d.keptCopy(ctx, t.Name, r.Version, r.Mark)
	}
	doc, err := d.store.TemplateVersionBefore(ctx, t.Name, t.Version, hub.Mark(t))
	if err != nil {
		return nil, err
	}
	return keptTemplate(t.Name, doc)
}

// keptCopy is Graft's copy of one version of a template, at this mark;
// nil when it keeps none.
func (d *Desk) keptCopy(ctx context.Context, name string, version int, mark string) (*program.Template, error) {
	doc, err := d.store.TemplateVersion(ctx, name, version, mark)
	if err != nil {
		return nil, err
	}
	return keptTemplate(name, doc)
}

func keptTemplate(name string, doc []byte) (*program.Template, error) {
	if doc == nil {
		return nil, nil
	}
	var old program.Template
	if err := json.Unmarshal(doc, &old); err != nil {
		return nil, fmt.Errorf("read the kept copy of %s: %w", name, err)
	}
	return &old, nil
}

package program

import (
	"fmt"
	"regexp"
	"strings"
)

// What a template names that the catalog already knows, it links
// (GRF-5009, GRF-6007): its model is an entity of the blueprint the
// program file names in models.blueprint, keyed by the model's id, and
// its image one of the blueprint in images.blueprint, keyed as the catalog
// keys an image. A program that names no blueprint for one links nothing
// for it.

// Link names the catalog blueprint whose entities are one kind of thing a
// template names.
type Link struct {
	Blueprint string `yaml:"blueprint"`
}

// blueprintID is the shape of a catalog blueprint's id.
var blueprintID = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func (l *Link) check(key string) error {
	if l.Blueprint != "" && !blueprintID.MatchString(l.Blueprint) {
		return fmt.Errorf("%s.blueprint %q: want a catalog blueprint's id, lowercase letters, digits, and underscores", key, l.Blueprint)
	}
	return nil
}

// entity is the entity keyed key in the link's blueprint, or empty when
// the program names no blueprint for it.
func (l Link) entity(key string) string {
	if l.Blueprint == "" || key == "" {
		return ""
	}
	return l.Blueprint + ":" + key
}

// ModelEntity is the catalog entity of a model, or empty when the program
// names no models blueprint.
func (p *Program) ModelEntity(model string) string { return p.Models.entity(model) }

// ImageEntity is the catalog entity of an image, or empty when the program
// names no images blueprint.
func (p *Program) ImageEntity(image string) string { return p.Images.entity(ImageKey(image)) }

// ImageKey is an image as the catalog keys it, registry/repository:tag:
// a digest the template pins after the tag is its own, and left out.
func ImageKey(image string) string {
	key, _, _ := strings.Cut(image, "@")
	return key
}

// Package islecompat bridges the template ID format of the pinned Isle release.
package islecompat

import (
	"strings"

	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/isle"
)

// Isle v0.7.0 uses request-ID syntax for template labels. Uppercase D cannot
// occur in Atoll names, so encoding a dot is collision-free and length-safe.
// Drop this shim when Atoll's minimum Isle version includes Spec.ValidTemplate.
func WireSpec(s isle.Spec) isle.Spec {
	if _, modern := any(s).(interface{ ValidTemplate() bool }); !modern && strings.Contains(s.Template, ".") && sandbox.ValidTemplateName(s.Template) {
		s.Template = strings.ReplaceAll(s.Template, ".", "D")
	}
	return s
}

// Validate keeps Atoll's canonical dotted label in adapters that own the wire
// format. Only the copy passed to the older Isle validator is encoded.
func Validate(s isle.Spec, c isle.Capabilities) error {
	if strings.Contains(s.Template, ".") && !sandbox.ValidTemplateName(s.Template) {
		return isle.ErrInvalid
	}
	return WireSpec(s).Validate(c)
}

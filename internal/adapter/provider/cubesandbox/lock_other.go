//go:build !linux && !darwin

package cubesandbox

import (
	"context"
	"github.com/luminyra/isle"
)

func (p *Provider) lock(context.Context, string) (func(), error) { return nil, isle.ErrUnsupported }

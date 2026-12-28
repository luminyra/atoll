package dockernative

import (
	"context"
	"fmt"
	"github.com/luminyra/isle"
	"net/http"
)

func (p *Provider) detach(ctx context.Context, id string, argv []string) error {
	execID, err := p.createExec(ctx, id, argv, false)
	if err != nil {
		return err
	}
	if err = p.call(ctx, http.MethodPost, "/exec/"+execID+"/start", nil, map[string]bool{"Detach": true}, nil); err != nil {
		return fmt.Errorf("%w: %w", isle.ErrUnknown, err)
	}
	return nil
}

package atoll

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// bind identifies the backend and the template's revision and makes this
// controller the current one.
func (s *Service) bind(ctx context.Context) error {
	if err := s.identify(); err != nil {
		return err
	}
	spec := s.c.Template
	body, err := json.Marshal([]any{spec.Template, spec.Image, spec.CPU, spec.MemoryMiB, spec.Require})
	if err != nil {
		return err
	}
	s.revision = fmt.Sprintf("%x", sha256.Sum256(body))
	_, err = s.cmd().bind.Handle(ctx, bindController{})
	return err
}

// bindController is the input of Bind; the controller binds itself.
type bindController struct{}

// bind records the backend and revision of this controller, in a
// transaction that fails with ErrBackend while leases of another backend
// are active.
type bind struct{ s *Service }

func (h bind) Handle(ctx context.Context, _ bindController) (struct{}, error) {
	tx := h.s.db.Conn(ctx)
	// Serialize reconfiguration with admissions. Old controllers cannot
	// reserve new leases after another backend has taken over.
	if _, err := tx.ExecContext(ctx, `INSERT INTO controller_binding VALUES(true,$1,$2)
 ON CONFLICT(singleton) DO UPDATE SET backend=excluded.backend, revision=excluded.revision`, h.s.backend, h.s.revision); err != nil {
		return struct{}{}, err
	}
	var incompatible bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE actual<>'gone' AND backend<>$1)", h.s.backend).Scan(&incompatible); err != nil {
		return struct{}{}, err
	}
	if incompatible {
		return struct{}{}, ErrBackend
	}
	return struct{}{}, nil
}

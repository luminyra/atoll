package atoll

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// Definition is a version of a template to publish, and who may use the
// template.
type Definition struct {
	Name string `toml:"name"`
	// Image names the image by its digest, name@sha256:…, so that a version
	// always runs the same.
	Image     string `toml:"image"`
	CPU       int    `toml:"cpu"`
	MemoryMiB int    `toml:"memory_mib"`
	// DiskMiB is passed to the backend, which may not enforce it; zero asks
	// for no limit.
	DiskMiB int `toml:"disk_mib"`
	// DefaultTTL is how long a sandbox lives unless its caller says, and
	// MaxTTL how long at most, extensions included, up to 24 hours.
	DefaultTTL time.Duration `toml:"default_ttl"`
	MaxTTL     time.Duration `toml:"max_ttl"`
	// Public lets the sandboxes reach the public Internet. Domains instead
	// names what they reach and nothing else, such as "pypi.org" or
	// "*.example.com". Without either they reach nothing. No template can
	// open an internal network, not even through a name that resolves into
	// one.
	Public  bool     `toml:"public"`
	Domains []string `toml:"domains"`
	// Previews lets the callers of the sandboxes make links to programs in
	// them, for browsers. Whoever has a link sees what the program shows, and
	// its pages can pass on what the sandbox knows, whatever its network.
	Previews bool `toml:"previews"`
	// Credentials are added to requests of the sandboxes to some of Domains.
	Credentials []Credential `toml:"credentials"`
	// Warm is how many sandboxes may run in advance, to be handed out at once.
	// There are as many as were asked for lately, up to this, and none while
	// nobody uses the template. Each counts towards the capacity.
	Warm int `toml:"warm"`
	// Allow lists who may use the template: "APP" for all of a Ward app, or
	// "APP/ORGANIZATION". Empty is nobody.
	Allow []string `toml:"allow"`
}

var (
	templateName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	pinnedImage  = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
	accessID     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

func (d Definition) Validate() error {
	bad := func(text string) error { return refuse(isle.ErrInvalid, text) }
	switch {
	case !templateName.MatchString(d.Name):
		return bad("name must be 1 to 64 lower-case letters, digits, dots, dashes and underscores")
	case !pinnedImage.MatchString(d.Image):
		return bad("image must name its digest: name@sha256:…")
	case d.CPU < 1, d.MemoryMiB < 128:
		return bad("cpu must be at least 1 and memory_mib at least 128")
	case d.DiskMiB < 0:
		return bad("disk_mib must not be negative")
	case d.Warm < 0, d.Warm > maxWarm:
		return bad(fmt.Sprintf("warm must be 0 to %d", maxWarm))
	case d.DefaultTTL < time.Second, d.MaxTTL < d.DefaultTTL, d.MaxTTL > 24*time.Hour:
		return bad("default_ttl must be at least 1s, and max_ttl between default_ttl and 24h")
	case d.Public && len(d.Domains) > 0:
		return bad("public and domains exclude each other")
	}
	for _, name := range d.Domains {
		if !isle.ValidDomain(name) {
			return bad("domains takes lower-case names, with *. in front for those beneath, not " + name)
		}
	}
	if err := d.validCredentials(); err != nil {
		return err
	}
	for _, a := range d.Allow {
		app, org, both := strings.Cut(a, "/")
		if !accessID.MatchString(app) || both && !accessID.MatchString(org) {
			return bad("allow takes APP or APP/ORGANIZATION, not " + a)
		}
	}
	return nil
}

// version is a row of template_versions.
type version struct {
	Template    string
	Version     int
	Image       string
	CPU         int   `db:"cpu"`
	MemoryMiB   int   `db:"memory_mib"`
	DiskMiB     int   `db:"disk_mib"`
	DefaultTTL  int64 `db:"default_ttl_seconds"`
	MaxTTL      int64 `db:"max_ttl_seconds"`
	Public      bool
	Domains     cask.JSON[[]string]
	Previews    bool
	Credentials cask.JSON[[]Credential]
	Warm        int
	CreatedBy   string
	CreatedAt   time.Time
	RevokedAt   *time.Time
}

const versionColumns = "v.template,v.version,v.image,v.cpu,v.memory_mib,v.disk_mib,v.default_ttl_seconds,v.max_ttl_seconds,v.public,v.domains,v.previews,v.credentials,v.warm,v.created_by,v.created_at,v.revoked_at"

// offered matches a template t that its access list gives the caller, @app
// in the organization @org.
const offered = "EXISTS(SELECT 1 FROM template_access a WHERE a.template=t.name AND a.app_id=@app AND a.organization_id IN ('',@org))"

func (v version) same(d Definition) bool {
	return v.Image == d.Image && v.CPU == d.CPU && v.MemoryMiB == d.MemoryMiB && v.DiskMiB == d.DiskMiB && v.Public == d.Public && v.Previews == d.Previews && v.Warm == d.Warm &&
		v.DefaultTTL == int64(d.DefaultTTL/time.Second) && v.MaxTTL == int64(d.MaxTTL/time.Second) && slices.Equal(v.Domains.V, domains(d)) &&
		slices.EqualFunc(v.Credentials.V, d.Credentials, func(a, b Credential) bool { return reflect.DeepEqual(a, b) })
}

func domains(d Definition) []string {
	list := slices.Clone(d.Domains)
	slices.Sort(list)
	return append([]string{}, slices.Compact(list)...)
}

// Offer is a template that a caller may use, in its current version.
type Offer struct {
	Name              string   `json:"name"`
	Version           int      `json:"version"`
	CPU               int      `json:"cpu"`
	MemoryMiB         int      `json:"memory_mib"`
	DiskMiB           int      `json:"disk_mib,omitempty"`
	DefaultTTLSeconds int64    `json:"default_ttl_seconds"`
	MaxTTLSeconds     int64    `json:"max_ttl_seconds"`
	Public            bool     `json:"public"`
	Domains           []string `json:"domains"`
	Previews          bool     `json:"previews"`
	// Credentials are added to requests of the sandbox by atoll. Their values
	// are not here.
	Credentials []Credential `json:"credentials"`
}

// Offers returns the templates that the caller of token may use now.
func (s *Service) Offers(ctx context.Context, token string) ([]Offer, error) {
	return s.cmd().templates.Handle(ctx, listTemplates{Token: token})
}

// listTemplates is the input of Offers.
type listTemplates struct{ Token string }

func (in listTemplates) bearer() string { return in.Token }

type offers struct{ s *Service }

func (h offers) Handle(ctx context.Context, _ listTemplates) ([]Offer, error) {
	c := callerOf(ctx)
	rows, err := h.s.db.List[version](ctx, "SELECT "+versionColumns+` FROM templates t JOIN template_versions v ON v.template=t.name AND v.version=t.current
 WHERE NOT t.disabled AND v.revoked_at IS NULL AND `+offered+" ORDER BY t.name", cask.Args{"app": c.App, "org": c.Org})
	out := make([]Offer, len(rows))
	for i, v := range rows {
		out[i] = Offer{
			Name: v.Template, Version: v.Version, CPU: v.CPU, MemoryMiB: v.MemoryMiB, DiskMiB: v.DiskMiB,
			DefaultTTLSeconds: v.DefaultTTL, MaxTTLSeconds: v.MaxTTL, Public: v.Public, Domains: v.Domains.V, Previews: v.Previews, Credentials: append([]Credential{}, v.Credentials.V...),
		}
	}
	return out, err
}

// Template is a template as operators see it.
type Template struct {
	Name string `json:"name"`
	// Current is the version of new leases, nil after it was revoked.
	Current  *int              `json:"current"`
	Disabled bool              `json:"disabled"`
	Allow    []string          `json:"allow"`
	Versions []TemplateVersion `json:"versions"`
}

// TemplateVersion is one version of a Template.
type TemplateVersion struct {
	Version           int          `json:"version"`
	Image             string       `json:"image"`
	CPU               int          `json:"cpu"`
	MemoryMiB         int          `json:"memory_mib"`
	DiskMiB           int          `json:"disk_mib"`
	DefaultTTLSeconds int64        `json:"default_ttl_seconds"`
	MaxTTLSeconds     int64        `json:"max_ttl_seconds"`
	Public            bool         `json:"public"`
	Domains           []string     `json:"domains"`
	Previews          bool         `json:"previews"`
	Credentials       []Credential `json:"credentials"`
	Warm              int          `json:"warm"`
	CreatedBy         string       `json:"created_by"`
	CreatedAt         time.Time    `json:"created_at"`
	RevokedAt         *time.Time   `json:"revoked_at,omitempty"`
	// Leases is how many leases of the version are active.
	Leases int `json:"active_leases"`
}

// Templates lists every template with its versions, the latest first.
func (s *Service) Templates(ctx context.Context) ([]Template, error) {
	type row struct {
		Name     string
		Current  *int
		Disabled bool
	}
	rows, err := s.db.List[row](ctx, "SELECT name,current,disabled FROM templates ORDER BY name")
	if err != nil {
		return nil, err
	}
	out := make([]Template, len(rows))
	for i, r := range rows {
		t := Template{Name: r.Name, Current: r.Current, Disabled: r.Disabled}
		args := cask.Args{"name": r.Name}
		if t.Allow, err = s.db.List[string](ctx, "SELECT app_id||CASE organization_id WHEN '' THEN '' ELSE '/'||organization_id END FROM template_access WHERE template=@name ORDER BY 1", args); err != nil {
			return nil, err
		}
		versions, err := s.db.List[version](ctx, "SELECT "+versionColumns+" FROM template_versions v WHERE v.template=@name ORDER BY v.version DESC", args)
		if err != nil {
			return nil, err
		}
		type count struct{ Version, Leases int }
		counts, err := s.db.List[count](ctx, "SELECT version,count(*) AS leases FROM leases WHERE template=@name AND actual<>'gone' GROUP BY version", args)
		if err != nil {
			return nil, err
		}
		active := map[int]int{}
		for _, c := range counts {
			active[c.Version] = c.Leases
		}
		for _, v := range versions {
			t.Versions = append(t.Versions, TemplateVersion{
				Version: v.Version, Image: v.Image, CPU: v.CPU, MemoryMiB: v.MemoryMiB, DiskMiB: v.DiskMiB,
				DefaultTTLSeconds: v.DefaultTTL, MaxTTLSeconds: v.MaxTTL, Public: v.Public, Domains: v.Domains.V, Previews: v.Previews, Credentials: append([]Credential{}, v.Credentials.V...), Warm: v.Warm,
				CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt, RevokedAt: v.RevokedAt, Leases: active[v.Version],
			})
		}
		out[i] = t
	}
	return out, nil
}

// Publish implements Operator.
func (s *Service) Publish(ctx context.Context, operator string, t Definition) (int, error) {
	return s.cmd().publish.Handle(ctx, publishTemplate{Operator: operator, Definition: t})
}

// publishTemplate is the input of Publish.
type publishTemplate struct {
	Operator string
	Definition
}

// publish adds a version and makes it the current one, in one transaction
// that locks the template. A disabled template stays disabled.
type publish struct{ s *Service }

func (h publish) Handle(ctx context.Context, in publishTemplate) (int, error) {
	// The operators' commands read the configuration that atoll serves with.
	if _, err := h.s.credentials(in.Credentials); err != nil {
		return 0, err
	}
	db := h.s.db
	args := cask.Args{"name": in.Name}
	if _, err := db.Exec(ctx, "INSERT INTO templates(name) VALUES(@name) ON CONFLICT(name) DO UPDATE SET updated_at=now()", args); err != nil {
		return 0, err
	}
	number := 0
	current, err := db.Get[version](ctx, "SELECT "+versionColumns+" FROM template_versions v JOIN templates t ON t.name=v.template AND t.current=v.version WHERE t.name=@name", args)
	switch {
	case err == nil && current.same(in.Definition):
		number = current.Version
	case err != nil && !errors.Is(err, cask.ErrNotFound):
		return 0, err
	default:
		number, err = db.Get[int](ctx, `INSERT INTO template_versions(template,version,image,cpu,memory_mib,disk_mib,default_ttl_seconds,max_ttl_seconds,public,domains,previews,credentials,warm,created_by)
 VALUES(@name,(SELECT coalesce(max(version),0)+1 FROM template_versions WHERE template=@name),@image,@cpu,@memory,@disk,@default,@max,@public,@domains,@previews,@credentials,@warm,@operator) RETURNING version`,
			cask.Args{
				"name": in.Name, "image": in.Image, "cpu": in.CPU, "memory": in.MemoryMiB, "disk": in.DiskMiB,
				"default": int64(in.DefaultTTL / time.Second), "max": int64(in.MaxTTL / time.Second),
				"public": in.Public, "domains": cask.JSON[[]string]{V: domains(in.Definition)}, "previews": in.Previews, "credentials": cask.JSON[[]Credential]{V: append([]Credential{}, in.Credentials...)}, "warm": in.Warm, "operator": in.Operator,
			})
		if err != nil {
			return 0, err
		}
		if _, err := db.Exec(ctx, "UPDATE templates SET current=@version WHERE name=@name", cask.Args{"name": in.Name, "version": number}); err != nil {
			return 0, err
		}
	}
	if _, err := db.Exec(ctx, "DELETE FROM template_access WHERE template=@name", args); err != nil {
		return 0, err
	}
	for _, a := range in.Allow {
		app, org, _ := strings.Cut(a, "/")
		if _, err := db.Exec(ctx, "INSERT INTO template_access VALUES(@name,@app,@org) ON CONFLICT DO NOTHING", cask.Args{"name": in.Name, "app": app, "org": org}); err != nil {
			return 0, err
		}
	}
	return number, h.s.record(ctx, in.Operator, "template.publish", "template", in.Name, map[string]any{
		"version": number, "image": in.Image, "public": in.Public, "domains": domains(in.Definition), "previews": in.Previews, "credentials": in.Credentials, "warm": in.Warm, "allow": in.Allow,
	})
}

// Rollback implements Operator.
func (s *Service) Rollback(ctx context.Context, operator, template string, version int) error {
	_, err := s.cmd().rollback.Handle(ctx, rollbackTemplate{operator, template, version})
	return err
}

// rollbackTemplate is the input of Rollback.
type rollbackTemplate struct {
	Operator, Name string
	Version        int
}

type rollback struct{ s *Service }

func (h rollback) Handle(ctx context.Context, in rollbackTemplate) (struct{}, error) {
	err := h.s.changeTemplate(ctx, `UPDATE templates SET current=@version,updated_at=now() WHERE name=@name
 AND EXISTS(SELECT 1 FROM template_versions WHERE template=@name AND version=@version AND revoked_at IS NULL)`, cask.Args{"name": in.Name, "version": in.Version})
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, h.s.record(ctx, in.Operator, "template.rollback", "template", in.Name, map[string]any{"version": in.Version})
}

func (s *Service) changeTemplate(ctx context.Context, statement string, args cask.Args) error {
	res, err := s.db.Exec(ctx, statement, args)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return refuse(isle.ErrInvalid, "no such template or version, or it was revoked")
	}
	return nil
}

// Disable implements Operator.
func (s *Service) Disable(ctx context.Context, operator, template string, disabled bool) error {
	_, err := s.cmd().disable.Handle(ctx, disableTemplate{operator, template, disabled})
	return err
}

// disableTemplate is the input of Disable.
type disableTemplate struct {
	Operator, Name string
	Disabled       bool
}

type disable struct{ s *Service }

func (h disable) Handle(ctx context.Context, in disableTemplate) (struct{}, error) {
	err := h.s.changeTemplate(ctx, "UPDATE templates SET disabled=@disabled,updated_at=now() WHERE name=@name", cask.Args{"name": in.Name, "disabled": in.Disabled})
	if err != nil {
		return struct{}{}, err
	}
	action := "template.enable"
	if in.Disabled {
		action = "template.disable"
	}
	return struct{}{}, h.s.record(ctx, in.Operator, action, "template", in.Name, nil)
}

// Revoke implements Operator.
func (s *Service) Revoke(ctx context.Context, operator, template string, version int) (int, error) {
	return s.cmd().revoke.Handle(ctx, revokeVersion{operator, template, version})
}

// revokeVersion is the input of Revoke.
type revokeVersion struct {
	Operator, Name string
	Version        int
}

// revoke locks the template first, as an admission does, so that no lease of
// the version slips in. Without a current version the template admits
// nothing until another is published or rolled back to.
type revoke struct{ s *Service }

func (h revoke) Handle(ctx context.Context, in revokeVersion) (int, error) {
	args := cask.Args{"name": in.Name, "version": in.Version}
	if err := h.s.changeTemplate(ctx, `UPDATE templates SET current=CASE WHEN current=@version THEN NULL ELSE current END,updated_at=now() WHERE name=@name
 AND EXISTS(SELECT 1 FROM template_versions WHERE template=@name AND version=@version)`, args); err != nil {
		return 0, err
	}
	if _, err := h.s.db.Exec(ctx, "UPDATE template_versions SET revoked_at=coalesce(revoked_at,now()) WHERE template=@name AND version=@version", args); err != nil {
		return 0, err
	}
	res, err := h.s.db.Exec(ctx, "UPDATE leases SET desired='gone',end_reason='revoked' WHERE template=@name AND version=@version AND desired='running' AND actual<>'gone'", args)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), h.s.record(ctx, in.Operator, "template.revoke", "template", in.Name, map[string]any{"version": in.Version, "leases": n})
}

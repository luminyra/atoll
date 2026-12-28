package sandbox

// Caller is a person or a machine of an application.
type Caller struct {
	App string
	// Org is the organization the token speaks for, empty without one.
	Org string
	// ID is the user's or machine's ID.
	ID string
}

// Tenant names whose quota the caller's leases count against: the
// organization's, or the caller's own.
func (c Caller) Tenant() string {
	if c.Org != "" {
		return c.App + "/org/" + c.Org
	}
	return c.App + "/user/" + c.ID
}

// Valid reports whether the caller has both an App and an ID.
func (c Caller) Valid() bool {
	return c.App != "" && c.ID != ""
}

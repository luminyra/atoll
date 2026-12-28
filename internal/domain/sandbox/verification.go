package sandbox

import "strings"

const (
	// DefaultProbeImage is Alpine 3.23.
	DefaultProbeImage = "alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2"
	// ProbeDomain is reached where a policy allows it during verification.
	ProbeDomain = "example.com"
	// AgentPort is where OpenSandbox's agent listens in every sandbox.
	AgentPort = "44772"
	// ProbeMemory is the memory of atoll's own probe sandboxes in MiB.
	ProbeMemory = 256
)

// Verification is what Verify found.
type Verification struct {
	ID             string   `json:"id"`
	Backend        string   `json:"backend"`
	BackendVersion string   `json:"backend_version"`
	Network        bool     `json:"network"`
	Peers          bool     `json:"peers"`
	Resources      bool     `json:"resources"`
	Disk           bool     `json:"disk"`
	Credentials    bool     `json:"credentials"`
	Tried          []string `json:"tried"`
	Checks         []Check  `json:"checks"`
}

// Check is one test of a Verification.
type Check struct {
	Group  string `json:"group"`
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// Outcome interprets a netcat probe line as open, refused, blocked, or unclear.
func Outcome(line string) string {
	low := strings.ToLower(line)
	for _, o := range []struct{ word, outcome string }{
		{" open", "open"},
		{"refused", "refused"},
		{"timed out", "blocked"},
		{"unreachable", "blocked"},
		{"not permitted", "blocked"},
		{"bad address", "blocked"},
	} {
		if strings.Contains(low, o.word) {
			return o.outcome
		}
	}
	return "unclear: " + line
}

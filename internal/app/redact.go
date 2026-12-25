package app

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var passwordField = regexp.MustCompile(`(?i)(password\s*=\s*)('[^']*'|\S+)`)

// redact returns an error that reads "msg: cause", where the cause no
// longer holds the database URL or password or the provider key, so that an
// operator can tell why startup failed without the log leaking credentials.
func redact(msg string, err error, cfg Config) error {
	cause := err.Error()
	secrets := []string{cfg.Database.URL, cfg.Database.Password, cfg.ProviderKey, cfg.Ward.Events.NATS.URL}
	for _, raw := range []string{cfg.Database.URL, cfg.Ward.Events.NATS.URL} {
		if u, perr := url.Parse(raw); perr == nil && u.User != nil {
			if p, ok := u.User.Password(); ok {
				_, escaped, _ := strings.Cut(u.User.String(), ":")
				secrets = append(secrets, escaped, p)
			}
		}
	}
	for _, v := range cfg.Credentials {
		secrets = append(secrets, v)
	}
	for _, s := range secrets {
		if s != "" {
			cause = strings.ReplaceAll(cause, s, "[redacted]")
		}
	}
	cause = passwordField.ReplaceAllString(cause, "${1}[redacted]")
	return errors.New(msg + ": " + cause)
}

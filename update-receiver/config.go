package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"
	"golang.org/x/time/rate"
	"gopkg.in/yaml.v3"
)

const (
	perSecond, burst = 20, 100 // correctly signed checks of one app
	maxAnswer        = 4096    // bytes of an answer: ProxCloud reads no more
)

var (
	appName  = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`) // also a channel
	dimName  = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)
	dimValue = regexp.MustCompile(`^[a-z0-9._-]{1,32}$`)
	digits   = regexp.MustCompile(`^[0-9]+$`)
	stable   = regexp.MustCompile(`^(0|[1-9]\d{0,3})\.(0|[1-9]\d{0,3})\.(0|[1-9]\d{0,3})$`)
	quoted   = regexp.MustCompile("`[^`]*`")
	// The names an event uses for itself.
	reserved = []string{"app", "channel", "version", "previous_version", "first", "up_to_date"}
)

// app is one app of apps.yaml (README.md, "Configuration").
type app struct {
	URL      string
	Channels []string
	Publish  struct {
		RepositoryID string `yaml:"repository_id"`
		WorkflowRef  string `yaml:"workflow_ref"`
	}
	Count *struct {
		Dimensions      map[string][]string
		BlockedVersions []string `yaml:"blocked_versions"`
		Jumps           []struct {
			Day, Version string
			Count        *bool
		}
		PostHog bool `yaml:"posthog"`
	}

	name    string
	master  []byte
	limiter *rate.Limiter
}

// settings are the apps and the secrets, checked.
type settings struct {
	apps       map[string]*app
	idSecret   []byte
	posthogKey string
}

// load reads the configuration and its secrets. An error is one line that names the field and never a value.
func load(file []byte, getenv func(string) string) (*settings, error) {
	var in struct{ Apps map[string]*app }
	dec := yaml.NewDecoder(bytes.NewReader(file))
	dec.KnownFields(true)
	if err := dec.Decode(&in); err != nil {
		text := err.Error()
		if te := (*yaml.TypeError)(nil); errors.As(err, &te) {
			text = te.Errors[0]
		}
		return nil, fmt.Errorf("configuration: %s", quoted.ReplaceAllString(text, "a value"))
	}
	if len(in.Apps) == 0 {
		return nil, errors.New("configuration: apps: there is none")
	}
	secret := func(name string) string { return strings.TrimSpace(getenv(name)) }
	set := &settings{apps: in.Apps, idSecret: []byte(secret("ID_SECRET")), posthogKey: secret("POSTHOG_KEY")}
	masters := map[string]string{}
	for name, a := range in.Apps {
		if !appName.MatchString(name) {
			return nil, errors.New("configuration: apps: an app id is not valid")
		}
		field, err := a.check(name)
		if err != nil {
			return nil, fmt.Errorf("configuration: apps.%s.%s: %w", name, field, err)
		}
		if a.Count == nil {
			continue
		}
		variable := "MASTER_" + strings.ReplaceAll(strings.ToUpper(name), "-", "_")
		master := secret(variable)
		if master == "" {
			return nil, fmt.Errorf("environment: %s is missing", variable)
		}
		if other, ok := masters[master]; ok {
			return nil, fmt.Errorf("environment: %s and %s are equal", min(variable, other), max(variable, other))
		}
		masters[master], a.master = variable, []byte(master)
		if len(set.idSecret) == 0 {
			return nil, errors.New("environment: ID_SECRET is missing")
		}
		if a.Count.PostHog && set.posthogKey == "" {
			return nil, errors.New("environment: POSTHOG_KEY is missing")
		}
	}
	return set, nil
}

// check completes the app. An error comes with the name of its field.
func (a *app) check(name string) (string, error) {
	if a == nil {
		return "url", errors.New("missing")
	}
	a.name, a.limiter = name, rate.NewLimiter(perSecond, burst)
	host, path, _ := strings.Cut(strings.TrimPrefix(a.URL, "https://"), "/")
	path, _, _ = strings.Cut(path, "?")
	path, _, _ = strings.Cut(path, "#")
	u, err := url.Parse(a.address("1.0.0"))
	if err != nil || !strings.HasPrefix(a.URL, "https://") || host == "" || u.Host != host ||
		strings.Count(a.URL, "{version}") != 1 || !strings.Contains(path, "{version}") {
		return "url", errors.New("must be https:// with one {version} in the path")
	}
	if a.Channels == nil {
		a.Channels = []string{"stable"}
	}
	if len(a.Channels) > 5 || !slices.Contains(a.Channels, "stable") || !names(a.Channels, appName) {
		return "channels", errors.New("must be 1 to 5 different names, one of them stable")
	}
	if !digits.MatchString(a.Publish.RepositoryID) {
		return "publish.repository_id", errors.New("must be digits")
	}
	if a.Publish.WorkflowRef == "" {
		return "publish.workflow_ref", errors.New("missing")
	}
	if a.Count == nil {
		return "", nil
	}
	if len(a.Count.Dimensions) > 4 {
		return "count.dimensions", errors.New("at most 4")
	}
	for name, values := range a.Count.Dimensions {
		if !dimName.MatchString(name) || slices.Contains(reserved, name) {
			return "count.dimensions", errors.New("a name is not valid or is reserved")
		}
		if len(values) < 1 || len(values) > 12 || !names(values, dimValue) {
			return "count.dimensions." + name, errors.New("must be 1 to 12 different values of a-z, 0-9, dot, _ and -")
		}
	}
	if !every(a.Count.BlockedVersions, isVersion) {
		return "count.blocked_versions", errors.New("one is not a version")
	}
	for _, j := range a.Count.Jumps {
		if _, err := time.Parse(time.DateOnly, j.Day); err != nil || !isVersion(j.Version) || j.Count == nil {
			return "count.jumps", errors.New("each needs a day, a version and count")
		}
	}
	return "", nil
}

func every(list []string, ok func(string) bool) bool {
	return !slices.ContainsFunc(list, func(s string) bool { return !ok(s) })
}

// names: each is of the form and there is no other like it.
func names(list []string, form *regexp.Regexp) bool {
	return every(list, form.MatchString) && len(slices.Compact(slices.Sorted(slices.Values(list)))) == len(list)
}

// isVersion: X.Y.Z, then maybe a semantic prerelease. No build data.
func isVersion(v string) bool {
	core, _, _ := strings.Cut(v, "-")
	return len(v) <= 64 && stable.MatchString(core) && !strings.Contains(v, "+") && semver.IsValid("v"+v)
}

// below: a is a lower version than b.
func below(a, b string) bool { return semver.Compare("v"+a, "v"+b) < 0 }

func (a *app) address(version string) string { return strings.Replace(a.URL, "{version}", version, 1) }

// release is what the CI of an app published for one channel.
type release struct{ version, notes string }

// answer is the body of check and latest. The address comes from the configuration, so a publisher cannot send one.
func (a *app) answer(r release) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(struct { // strings and a buffer: it cannot fail
		Version string `json:"version"`
		URL     string `json:"url"`
		Notes   string `json:"notes,omitempty"`
	}{r.version, a.address(r.version), r.notes})
	return bytes.TrimSpace(out.Bytes())
}

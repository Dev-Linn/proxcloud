package mcp

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Match the project API's bucket-name validation. The project API remains authoritative.
var bucketNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func validateBucketWrite(d toolDef, args map[string]any) error {
	// Unlike legacy strict tools, bucket mutations reject even null or fixed extra fields: a
	// null argument is "not set" everywhere else, but here dropping "force" or replacing "type"
	// would let a caller sound as if it asked for something the tool never offers.
	for name := range args {
		if !slices.ContainsFunc(d.params, func(p param) bool { return p.name == name && p.fixed == nil }) {
			return fmt.Errorf("unknown argument %q: %s does not take it", name, d.name)
		}
	}
	for _, p := range d.params {
		if p.fixed != nil {
			continue
		}
		raw, present := args[p.name]
		if !present {
			// dispatch reports a missing required argument; a null is present and refused below.
			continue
		}
		value, ok := raw.(string)
		if !ok || value == "" || strings.TrimSpace(value) != value {
			return fmt.Errorf("argument %q must be a non-empty string without surrounding whitespace", p.name)
		}
		switch p.name {
		case "bucketName":
			if _, err := netip.ParseAddr(value); err == nil || !bucketNamePattern.MatchString(value) || strings.Contains(value, "..") {
				return fmt.Errorf("argument %q must be a valid S3 bucket name", p.name)
			}
		case "id", "resourceId":
			if value == "." || value == ".." || strings.ContainsAny(value, `/\%`) {
				return fmt.Errorf("argument %q must be a single resource identifier", p.name)
			}
		}
	}
	return nil
}

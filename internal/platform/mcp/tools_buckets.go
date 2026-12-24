package mcp

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Match the project API's bucket-name and S3 key-name validation. The project API remains authoritative.
var (
	bucketNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	// Same rule as cephcred.ValidateKeyName: the name becomes part of the RGW/RustFS user id.
	s3KeyNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,30}[a-z0-9]$`)
)

// validateObjectStoreWrite checks the bucket and S3 key writes before any request is made.
func validateObjectStoreWrite(d toolDef, args map[string]any) error {
	// Unlike legacy strict tools, these mutations reject even null or fixed extra fields: a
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
		case "name":
			if !s3KeyNamePattern.MatchString(value) {
				return fmt.Errorf("argument %q must be a valid S3 access key name: 3 to 32 lowercase letters, digits and hyphens, starting and ending with a letter or digit", p.name)
			}
		case "id", "resourceId", "keyId":
			if value == "." || value == ".." || strings.ContainsAny(value, `/\%`) {
				return fmt.Errorf("argument %q must be a single resource identifier", p.name)
			}
		}
	}
	return nil
}

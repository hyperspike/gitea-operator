// Package cloudscan records the cloud resources the operator creates and
// writes them out as a Terraform plan, so IaC scanners such as trivy can
// check them.
//
// The operator provisions object storage (buckets, IAM users and service
// accounts, keys, policies) through the AWS, GCP and Azure SDKs at runtime, which no
// static scanner can see. A Recorder stands in for those cloud APIs: the
// operator's real client code runs against it, and each create call becomes a
// resource in the plan, with the values taken from the request the operator
// sent. Read-only calls are answered and not recorded. Any other call fails,
// so the plan never silently misses a resource the operator started creating.
package cloudscan

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

const (
	awsProvider    = "registry.terraform.io/hashicorp/aws"
	googleProvider = "registry.terraform.io/hashicorp/google"

	attrName   = "name"
	attrType   = "type"
	attrBucket = "bucket"
	attrKind   = "kind"
)

// ref is a resource attribute that points at another recorded resource. The
// plan's planned values carry the literal, and its configuration carries the
// reference, which is how scanners link one resource to another.
type ref struct {
	value   any
	address string
	attr    string
}

type resource struct {
	typ      string
	name     string
	provider string
	values   map[string]any
}

func (r *resource) address() string { return r.typ + "." + r.name }

// plan collects resources in the order they were created.
type plan struct {
	resources []*resource
	names     map[string]int
	// prefix starts every resource name, keeping plans that are scanned
	// together apart.
	prefix string
}

var nonIdent = regexp.MustCompile(`[^a-z0-9_]+`)

// add records a resource, naming it after the cloud identifier it was
// created with so findings point at something recognisable.
func (p *plan) add(typ, provider, id string, values map[string]any) *resource {
	if p.names == nil {
		p.names = map[string]int{}
	}
	name := strings.Trim(nonIdent.ReplaceAllString(strings.ToLower(p.prefix+"_"+id), "_"), "_")
	if name == "" || (name[0] >= '0' && name[0] <= '9') {
		name = "r_" + name
	}
	key := typ + "." + name
	p.names[key]++
	if n := p.names[key]; n > 1 {
		name = fmt.Sprintf("%s_%d", name, n)
	}
	r := &resource{typ: typ, name: name, provider: provider, values: values}
	p.resources = append(p.resources, r)
	return r
}

// Types lists the Terraform resource types recorded, in creation order.
func (p *plan) types() []string {
	out := make([]string, 0, len(p.resources))
	for _, r := range p.resources {
		out = append(out, r.typ)
	}
	return out
}

func literal(v any) any {
	switch t := v.(type) {
	case ref:
		return literal(t.value)
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, e := range t {
			m[k] = literal(e)
		}
		return m
	case []any:
		s := make([]any, len(t))
		for i, e := range t {
			s[i] = literal(e)
		}
		return s
	}
	return v
}

// expression renders a value the way `terraform show -json` renders a
// configuration expression.
func expression(v any) any {
	switch t := v.(type) {
	case ref:
		return map[string]any{"references": []string{t.address + "." + t.attr, t.address}}
	case []any:
		// Nested blocks are lists of objects; anything else is a constant.
		blocks := make([]any, 0, len(t))
		for _, e := range t {
			m, ok := e.(map[string]any)
			if !ok {
				return map[string]any{"constant_value": literal(t)}
			}
			blocks = append(blocks, expressions(m))
		}
		return blocks
	}
	return map[string]any{"constant_value": literal(v)}
}

func expressions(values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for k, v := range values {
		out[k] = expression(v)
	}
	return out
}

// MarshalJSON renders the plan in the `terraform show -json` format that
// IaC scanners read.
func (p *plan) MarshalJSON() ([]byte, error) {
	planned := make([]any, 0, len(p.resources))
	changes := make([]any, 0, len(p.resources))
	config := make([]any, 0, len(p.resources))
	providers := map[string]any{}
	for _, r := range p.resources {
		values := literal(r.values)
		key := r.provider[strings.LastIndex(r.provider, "/")+1:]
		providers[key] = map[string]any{attrName: key, "full_name": r.provider}
		planned = append(planned, map[string]any{
			"address":          r.address(),
			"mode":             "managed",
			attrType:           r.typ,
			attrName:           r.name,
			"provider_name":    r.provider,
			"schema_version":   0,
			"values":           values,
			"sensitive_values": map[string]any{},
		})
		changes = append(changes, map[string]any{
			"address":       r.address(),
			"mode":          "managed",
			attrType:        r.typ,
			attrName:        r.name,
			"provider_name": r.provider,
			"change": map[string]any{
				"actions":          []string{"create"},
				"before":           nil,
				"after":            values,
				"after_unknown":    map[string]any{},
				"before_sensitive": false,
				"after_sensitive":  map[string]any{},
			},
		})
		config = append(config, map[string]any{
			"address":             r.address(),
			"mode":                "managed",
			attrType:              r.typ,
			attrName:              r.name,
			"provider_config_key": key,
			"expressions":         expressions(r.values),
			"schema_version":      0,
		})
	}
	return json.Marshal(map[string]any{
		"format_version":    "1.2",
		"terraform_version": "1.9.0",
		"planned_values":    map[string]any{"root_module": map[string]any{"resources": planned}},
		"resource_changes":  changes,
		"configuration": map[string]any{
			"provider_config": providers,
			"root_module":     map[string]any{"resources": config},
		},
	})
}

// writeFile writes the plan as indented JSON.
func (p *plan) writeFile(path string) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

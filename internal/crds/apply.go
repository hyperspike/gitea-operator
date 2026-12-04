// Package crds installs the operator's CustomResourceDefinitions when the
// manager starts, as Cilium's operator does: neither the install bundle nor
// the Helm chart ships them, so the CRDs always match the running operator
// and uninstalling the operator never deletes them (or the resources in them).
package crds

import (
	"context"
	"fmt"

	"golang.org/x/mod/semver"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"hyperspike.io/forge-operator/config/crd/bases"
)

// The manager may create any CRD, since RBAC can't limit create by name, but
// may read and change only its own. It has no delete. resourceNames must list
// every CRD in config/crd/bases; TestRBACCoversEmbeddedCRDs checks it does.
//
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=create
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get;patch,resourceNames=auths.hyperspike.io;backups.hyperspike.io;forges.hyperspike.io;gitea.hyperspike.io;migraterepoes.hyperspike.io;oauthapps.hyperspike.io;orgs.hyperspike.io;repoes.hyperspike.io;runners.hyperspike.io;users.hyperspike.io;woodpeckeragents.hyperspike.io;woodpeckers.hyperspike.io

// VersionAnnotation records the operator release that last applied a CRD.
const VersionAnnotation = "hyperspike.io/operator-version"

// FieldOwner is the server-side apply field manager for the CRDs.
const FieldOwner = "forge-operator"

// Embedded returns the CRDs built into the operator.
func Embedded() ([]*apiextensionsv1.CustomResourceDefinition, error) {
	entries, err := bases.CRDs.ReadDir(".")
	if err != nil {
		return nil, err
	}
	var out []*apiextensionsv1.CustomResourceDefinition
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := bases.CRDs.ReadFile(entry.Name())
		if err != nil {
			return nil, err
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.Unmarshal(data, crd); err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		out = append(out, crd)
	}
	return out, nil
}

// Apply installs or updates the embedded CRDs. version is the operator's
// release (v1.2.3), or empty for a development build. A release never
// replaces a CRD that a newer release applied: during a rolling upgrade an
// old replica that restarts would otherwise put back the old schema. A
// development build always applies, and leaves the CRDs unversioned so the
// next release updates them.
func Apply(ctx context.Context, c client.Client, version string) error {
	log := logf.FromContext(ctx)
	crds, err := Embedded()
	if err != nil {
		return err
	}
	for _, crd := range crds {
		existing := &apiextensionsv1.CustomResourceDefinition{}
		if err := c.Get(ctx, client.ObjectKey{Name: crd.Name}, existing); err != nil {
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("getting CRD %s: %w", crd.Name, err)
			}
			existing = nil
		}
		if ok, reason := shouldApply(existing, version); !ok {
			log.Info("leaving CRD as it is", "name", crd.Name, "reason", reason)
			continue
		}
		if version != "" {
			if crd.Annotations == nil {
				crd.Annotations = map[string]string{}
			}
			crd.Annotations[VersionAnnotation] = version
		}
		crd.APIVersion = apiextensionsv1.SchemeGroupVersion.String()
		crd.Kind = "CustomResourceDefinition"
		log.Info("applying CRD", "name", crd.Name, "version", version)
		//nolint:staticcheck // client.Apply with a typed object is what we want here.
		if err := c.Patch(ctx, crd, client.Apply, client.ForceOwnership, client.FieldOwner(FieldOwner)); err != nil {
			return fmt.Errorf("applying CRD %s: %w", crd.Name, err)
		}
	}
	return nil
}

// shouldApply reports whether to apply a CRD over existing (nil when there
// is none), and why not when it shouldn't.
func shouldApply(existing *apiextensionsv1.CustomResourceDefinition, version string) (bool, string) {
	if existing == nil || version == "" {
		return true, ""
	}
	installed := existing.Annotations[VersionAnnotation]
	if !semver.IsValid(installed) || !semver.IsValid(version) {
		return true, ""
	}
	if semver.Compare(installed, version) > 0 {
		return false, fmt.Sprintf("installed by %s, newer than %s", installed, version)
	}
	return true, ""
}

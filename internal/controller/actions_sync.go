/*
Copyright 2026 Dan Molik.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// actionsTarget is the owner of Actions secrets and variables: a
// repository, an org or a user.
type actionsTarget interface {
	putSecret(name, value string) (*g.Response, error)
	deleteSecret(name string) (*g.Response, error)
	// getVariable returns the variable's value; a 404 means there is none.
	getVariable(name string) (string, *g.Response, error)
	createVariable(name, value string) (*g.Response, error)
	updateVariable(name, value string) (*g.Response, error)
	deleteVariable(name string) (*g.Response, error)
}

type repoActions struct {
	h           *g.Client
	owner, repo string
}

func (t repoActions) putSecret(name, value string) (*g.Response, error) {
	return t.h.CreateRepoActionSecret(t.owner, t.repo, name, g.CreateOrUpdateSecretOption{Data: value})
}
func (t repoActions) deleteSecret(name string) (*g.Response, error) {
	return t.h.DeleteRepoActionSecret(t.owner, t.repo, name)
}
func (t repoActions) getVariable(name string) (string, *g.Response, error) {
	v, resp, err := t.h.GetRepoActionVariable(t.owner, t.repo, name)
	if err != nil || v == nil {
		return "", resp, err
	}
	return v.Value, resp, nil
}
func (t repoActions) createVariable(name, value string) (*g.Response, error) {
	return t.h.CreateRepoActionVariable(t.owner, t.repo, name, value)
}
func (t repoActions) updateVariable(name, value string) (*g.Response, error) {
	return t.h.UpdateRepoActionVariable(t.owner, t.repo, name, value)
}
func (t repoActions) deleteVariable(name string) (*g.Response, error) {
	return t.h.DeleteRepoActionVariable(t.owner, t.repo, name)
}

type orgActions struct {
	h   *g.Client
	org string
}

func (t orgActions) putSecret(name, value string) (*g.Response, error) {
	return t.h.CreateOrgActionSecret(t.org, name, g.CreateOrUpdateSecretOption{Data: value})
}
func (t orgActions) deleteSecret(name string) (*g.Response, error) {
	return t.h.DeleteOrgActionSecret(t.org, name)
}
func (t orgActions) getVariable(name string) (string, *g.Response, error) {
	v, resp, err := t.h.GetOrgActionVariable(t.org, name)
	if err != nil || v == nil {
		return "", resp, err
	}
	return v.Data, resp, nil
}
func (t orgActions) createVariable(name, value string) (*g.Response, error) {
	return t.h.CreateOrgActionVariable(t.org, name, g.CreateActionVariableOption{Value: value})
}
func (t orgActions) updateVariable(name, value string) (*g.Response, error) {
	return t.h.UpdateOrgActionVariable(t.org, name, g.UpdateActionVariableOption{Name: name, Value: value})
}
func (t orgActions) deleteVariable(name string) (*g.Response, error) {
	return t.h.DeleteOrgActionVariable(t.org, name)
}

// userActions acts on the authenticated user's Actions settings, so h must
// be a Sudo client for the user (hclient.Client.Sudo).
type userActions struct {
	h *g.Client
}

func (t userActions) putSecret(name, value string) (*g.Response, error) {
	return t.h.CreateUserActionSecret(name, g.CreateOrUpdateSecretOption{Data: value})
}
func (t userActions) deleteSecret(name string) (*g.Response, error) {
	return t.h.DeleteUserActionSecret(name)
}
func (t userActions) getVariable(name string) (string, *g.Response, error) {
	v, resp, err := t.h.GetUserActionVariable(name)
	if err != nil || v == nil {
		return "", resp, err
	}
	return v.Data, resp, nil
}
func (t userActions) createVariable(name, value string) (*g.Response, error) {
	return t.h.CreateUserActionVariable(name, g.CreateActionVariableOption{Value: value})
}
func (t userActions) updateVariable(name, value string) (*g.Response, error) {
	return t.h.UpdateUserActionVariable(name, g.UpdateActionVariableOption{Name: name, Value: value})
}
func (t userActions) deleteVariable(name string) (*g.Response, error) {
	return t.h.DeleteUserActionVariable(name)
}

func isNotFound(resp *g.Response) bool {
	return resp != nil && resp.StatusCode == http.StatusNotFound
}

// secretValue reads one key of a Secret in ns. It also returns a string that
// changes whenever the Secret is replaced or written to, and says which key
// was read, for recording in status in place of anything derived from the
// value: a hash of a short secret could be reversed by anyone who can read
// the status.
func secretValue(ctx context.Context, c client.Reader, ns string, ref corev1.SecretKeySelector) (value, source string, err error) {
	secret := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ns}, secret); err != nil {
		return "", "", fmt.Errorf("reading secret %s: %w", ref.Name, err)
	}
	v, ok := secret.Data[ref.Key]
	if !ok {
		return "", "", fmt.Errorf("secret %s has no key %q", ref.Name, ref.Key)
	}
	return string(v), fmt.Sprintf("%s/%s:%s@%s", ref.Name, ref.Key, secret.UID, secret.ResourceVersion), nil
}

// syncActions brings target's Actions secrets and variables in line with
// spec, and records what it created in *status. It writes a secret again
// when its Kubernetes Secret changed, and removes the secrets and variables
// it created that the spec no longer lists. Others are left alone. Each
// change is recorded as it succeeds, so a failure part way doesn't repeat
// the work before it.
func syncActions(ctx context.Context, c client.Reader, ns string, target actionsTarget,
	spec *hyperv1.ActionsSpec, status **hyperv1.ActionsStatus) error {
	if spec == nil {
		spec = &hyperv1.ActionsSpec{}
	}
	if *status == nil {
		if len(spec.Secrets) == 0 && len(spec.Variables) == 0 {
			return nil
		}
		*status = &hyperv1.ActionsStatus{}
	}
	st := *status
	var errs []error

	for _, s := range spec.Secrets {
		value, source, err := secretValue(ctx, c, ns, s.SecretKeyRef)
		if err != nil {
			errs = append(errs, fmt.Errorf("actions secret %s: %w", s.Name, err))
			continue
		}
		i := slices.IndexFunc(st.Secrets, func(x hyperv1.ActionsSecretStatus) bool { return x.Name == s.Name })
		if i >= 0 && st.Secrets[i].Source == source {
			continue
		}
		if _, err := target.putSecret(s.Name, value); err != nil {
			errs = append(errs, fmt.Errorf("writing actions secret %s: %w", s.Name, err))
			continue
		}
		if i >= 0 {
			st.Secrets[i].Source = source
		} else {
			st.Secrets = append(st.Secrets, hyperv1.ActionsSecretStatus{Name: s.Name, Source: source})
		}
	}
	st.Secrets = slices.DeleteFunc(st.Secrets, func(x hyperv1.ActionsSecretStatus) bool {
		if slices.ContainsFunc(spec.Secrets, func(s hyperv1.ActionsSecret) bool { return s.Name == x.Name }) {
			return false
		}
		if resp, err := target.deleteSecret(x.Name); err != nil && !isNotFound(resp) {
			errs = append(errs, fmt.Errorf("deleting actions secret %s: %w", x.Name, err))
			return false
		}
		return true
	})

	for _, v := range spec.Variables {
		created, err := syncVariable(target, v)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		// A variable that was already there is updated but not recorded,
		// so it is left in place once the spec drops it.
		if created && !slices.Contains(st.Variables, v.Name) {
			st.Variables = append(st.Variables, v.Name)
		}
	}
	st.Variables = slices.DeleteFunc(st.Variables, func(name string) bool {
		if slices.ContainsFunc(spec.Variables, func(v hyperv1.ActionsVariable) bool { return v.Name == name }) {
			return false
		}
		if resp, err := target.deleteVariable(name); err != nil && !isNotFound(resp) {
			errs = append(errs, fmt.Errorf("deleting actions variable %s: %w", name, err))
			return false
		}
		return true
	})

	if len(st.Secrets) == 0 && len(st.Variables) == 0 {
		*status = nil
	}
	return errors.Join(errs...)
}

// syncVariable creates the variable, or updates it when its value differs,
// reporting whether it created it. The forge stores line breaks as \n.
func syncVariable(target actionsTarget, v hyperv1.ActionsVariable) (bool, error) {
	want := strings.ReplaceAll(v.Value, "\r\n", "\n")
	got, resp, err := target.getVariable(v.Name)
	switch {
	case err != nil && isNotFound(resp):
		if _, err := target.createVariable(v.Name, v.Value); err != nil {
			return false, fmt.Errorf("creating actions variable %s: %w", v.Name, err)
		}
		return true, nil
	case err != nil:
		return false, fmt.Errorf("reading actions variable %s: %w", v.Name, err)
	case strings.ReplaceAll(got, "\r\n", "\n") != want:
		if _, err := target.updateVariable(v.Name, v.Value); err != nil {
			return false, fmt.Errorf("updating actions variable %s: %w", v.Name, err)
		}
	}
	return false, nil
}

// actionsSecretRefs lists the Secret keys an ActionsSpec reads.
func actionsSecretRefs(spec *hyperv1.ActionsSpec) []*corev1.SecretKeySelector {
	if spec == nil {
		return nil
	}
	refs := make([]*corev1.SecretKeySelector, 0, len(spec.Secrets))
	for i := range spec.Secrets {
		refs = append(refs, &spec.Secrets[i].SecretKeyRef)
	}
	return refs
}

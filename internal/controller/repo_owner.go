/*
Copyright 2024.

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

	g "code.gitea.io/sdk/gitea"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	hclient "hyperspike.io/gitea-operator/internal/client"
)

var (
	errNoRepoOwner   = errors.New("repo must be created for either user or org")
	errTwoRepoOwners = errors.New("repo cannot be created for both user and org")
)

// repoOwner is the Gitea account a repository lives under. The account name
// matches the name of the User or Org resource that manages it.
type repoOwner struct {
	name   string
	isUser bool
}

func (o repoOwner) kind() string {
	if o.isUser {
		return "user"
	}
	return "org"
}

// resolveRepoOwner validates that exactly one owner is referenced and returns
// it along with a client for the owner's Gitea instance. The client is nil
// while the owner or its Gitea instance is still being provisioned; callers
// should requeue. A NotFound error means the owner resource does not exist.
func resolveRepoOwner(ctx context.Context, c client.Client, user *hyperv1.UserRef, org *hyperv1.OrgRef, ns string) (repoOwner, *hclient.Client, error) {
	var (
		owner       repoOwner
		instance    hyperv1.InstanceType
		instanceNS  string
		provisioned bool
	)
	switch {
	case user == nil && org == nil:
		return owner, nil, errNoRepoOwner
	case user != nil && org != nil:
		return owner, nil, errTwoRepoOwners
	case org != nil:
		o := &hyperv1.Org{}
		if err := c.Get(ctx, types.NamespacedName{Name: org.Name, Namespace: refNamespace(org.Namespace, ns)}, o); err != nil {
			return owner, nil, err
		}
		owner = repoOwner{name: o.Name}
		instance, instanceNS, provisioned = o.Spec.Instance, o.Namespace, o.Status.Provisioned
	default:
		u := &hyperv1.User{}
		if err := c.Get(ctx, types.NamespacedName{Name: user.Name, Namespace: refNamespace(user.Namespace, ns)}, u); err != nil {
			return owner, nil, err
		}
		owner = repoOwner{name: u.Name, isUser: true}
		instance, instanceNS, provisioned = u.Spec.Instance, u.Namespace, u.Status.Provisioned
	}
	if !provisioned {
		// the account doesn't exist in Gitea yet
		return owner, nil, nil
	}
	h, _, err := hclient.Build(ctx, c, &instance, instanceNS)
	return owner, h, err
}

func refNamespace(refNS, defaultNS string) string {
	if refNS == "" {
		return defaultNS
	}
	return refNS
}

// createRepo creates a repository under owner. User repositories go through
// the admin API, since the operator authenticates as the Gitea admin rather
// than as the user.
func createRepo(h *g.Client, owner repoOwner, opt g.CreateRepoOption) error {
	var err error
	if owner.isUser {
		_, _, err = h.AdminCreateRepo(owner.name, opt)
	} else {
		_, _, err = h.CreateOrgRepo(owner.name, opt)
	}
	return err
}

// deleteGiteaRepo deletes owner/name, treating an already-missing repo as success.
func deleteGiteaRepo(h *g.Client, owner repoOwner, name string) error {
	resp, err := h.DeleteRepo(owner.name, name)
	if err != nil && resp != nil && resp.StatusCode == 404 {
		return nil
	}
	return err
}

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
	"fmt"

	g "code.gitea.io/sdk/gitea"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	hclient "hyperspike.io/gitea-operator/internal/client"
)

var (
	errNoRepoOwner   = errors.New("repo must be created for either user or org")
	errTwoRepoOwners = errors.New("repo cannot be created for both user and org")
	// errOwnerNotFound wraps the NotFound for a missing User or Org, telling
	// it apart from a NotFound for the owner's Gitea or its admin Secret.
	errOwnerNotFound = errors.New("repo owner not found")
)

// repoOwner is the Gitea account a repository lives under: the User's name,
// or the Org's Gitea name.
type repoOwner struct {
	name   string
	isUser bool
	// instance is the owner's Gitea instance.
	instance types.NamespacedName
	// ref and refNS are the owner's spec.instance and namespace, which
	// tell whether a connection's token Secret is gone.
	ref   hyperv1.InstanceType
	refNS string
	// provisioned is true once the account exists in Gitea.
	provisioned bool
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
// should requeue. errOwnerNotFound means the owner resource does not exist;
// another NotFound is for its Gitea instance or the instance's admin Secret.
func resolveRepoOwner(ctx context.Context, c client.Client, user *hyperv1.UserRef, org *hyperv1.OrgRef, ns string) (repoOwner, *hclient.Client, error) {
	var (
		owner      repoOwner
		instance   hyperv1.InstanceType
		instanceNS string
	)
	switch {
	case user == nil && org == nil:
		return owner, nil, errNoRepoOwner
	case user != nil && org != nil:
		return owner, nil, errTwoRepoOwners
	case org != nil:
		o := &hyperv1.Org{}
		if err := c.Get(ctx, types.NamespacedName{Name: org.Name, Namespace: refNamespace(org.Namespace, ns)}, o); err != nil {
			return owner, nil, ownerGetError(err)
		}
		owner = repoOwner{name: o.GiteaName(), provisioned: o.Status.Provisioned}
		instance, instanceNS = o.Spec.Instance, o.Namespace
	default:
		u := &hyperv1.User{}
		if err := c.Get(ctx, types.NamespacedName{Name: user.Name, Namespace: refNamespace(user.Namespace, ns)}, u); err != nil {
			return owner, nil, ownerGetError(err)
		}
		owner = repoOwner{name: u.Name, isUser: true, provisioned: u.Status.Provisioned}
		instance, instanceNS = u.Spec.Instance, u.Namespace
	}
	owner.instance = instanceKey(instance, instanceNS)
	owner.ref, owner.refNS = instance, instanceNS
	if !owner.provisioned {
		// the account doesn't exist in Gitea yet
		return owner, nil, nil
	}
	h, _, err := hclient.Build(ctx, c, &instance, instanceNS)
	return owner, h, err
}

// ownerGetError marks a NotFound from reading the owner with
// errOwnerNotFound.
func ownerGetError(err error) error {
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: %w", errOwnerNotFound, err)
	}
	return err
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

// ownerOrGiteaGone reports whether err from resolveRepoOwner means the
// owner or its Gitea instance has been deleted, so there is no account left
// to delete a repository from. Other NotFounds, such as a missing admin
// Secret, don't count, except a connection's token Secret (see giteaGone).
func ownerOrGiteaGone(ctx context.Context, c client.Client, owner repoOwner, err error) bool {
	if errors.Is(err, errOwnerNotFound) {
		return true
	}
	if !apierrors.IsNotFound(err) || (owner.instance.Name == "" && owner.ref.Connection == nil) {
		return false
	}
	return giteaGone(ctx, c, owner.ref, owner.refNS)
}

// waitForOwner is the result for a repository whose owner had no client: an
// owner not yet in Gitea is watched, and otherwise it's the owner's Gitea
// being waited on (see waitForGitea).
func waitForOwner(ctx context.Context, c client.Client, owner repoOwner) ctrl.Result {
	if !owner.provisioned {
		return ctrl.Result{}
	}
	return waitForGitea(ctx, c, owner.instance)
}

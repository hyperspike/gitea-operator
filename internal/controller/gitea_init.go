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
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// The init containers that prepare the forge pod, in the order they run. The
// anvil image runs all but migrate, so the forge image needs no shell or
// tools beyond its own binary.
const (
	// initDirsContainer creates the data volume's directories and, in a
	// rootful pod, gives the volume to the git user.
	initDirsContainer = "init-directories"
	// initAppIniContainer writes app.ini from the <gitea>-inline-config
	// Secret and the GITEA__ variables.
	initAppIniContainer = "init-app-ini"
	// migrateContainer migrates the database with the forge's own binary, so
	// the schema always matches the forge's version. A restore runs before
	// it.
	migrateContainer = "migrate"
	// configureContainer creates the admin account from the <gitea>-admin
	// Secret, or resets its password to the Secret's on every start.
	configureContainer = "configure-gitea"
)

const (
	// anvilBinary is anvil's entrypoint in its image.
	anvilBinary = "/manager"
	// homeEnv names the home directory variable; gitHome is the git user's
	// home on the data volume.
	homeEnv = "HOME"
	gitHome = "/data/gitea/git"
	// dropAll drops every capability.
	dropAll corev1.Capability = "ALL"
)

// initContainers returns the forge pod's init containers. Rootless pods
// replace their security contexts (applyRestricted).
func initContainers(gitea *hyperv1.Gitea) []corev1.Container {
	// anvil's image runs as a user of its own; the init containers act as
	// the git user the forge runs as.
	asGit := &corev1.SecurityContext{
		RunAsUser:                nonRootID(),
		AllowPrivilegeEscalation: new(false),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{dropAll}},
	}
	return []corev1.Container{
		{
			Name:         initDirsContainer,
			Env:          env(nil),
			Image:        anvilImage(gitea),
			VolumeMounts: volumes(nil),
			Command:      []string{anvilBinary, "init-dirs"},
			// Root, to give a volume a previous pod or image left to root
			// to the git user.
			SecurityContext: &corev1.SecurityContext{RunAsUser: new(int64(0))},
		},
		{
			Name:            initAppIniContainer,
			Env:             env(nil),
			Image:           anvilImage(gitea),
			VolumeMounts:    volumes(map[string]string{"inline-config-sources": "/env-to-ini-mounts/inlines/"}),
			Command:         []string{anvilBinary, "env-to-ini"},
			SecurityContext: asGit.DeepCopy(),
		},
		{
			Name:         migrateContainer,
			Env:          env(map[string]string{homeEnv: gitHome}),
			Image:        image(gitea),
			VolumeMounts: volumes(nil),
			// Forgejo's image ships gitea as an alias of its binary.
			Command:         []string{"gitea", "migrate"},
			SecurityContext: &corev1.SecurityContext{RunAsUser: nonRootID()},
		},
		{
			Name:            configureContainer,
			Env:             env(map[string]string{homeEnv: gitHome}),
			Image:           anvilImage(gitea),
			VolumeMounts:    volumes(nil),
			Command:         []string{anvilBinary, "configure"},
			SecurityContext: asGit.DeepCopy(),
		},
	}
}

// containerNamed returns the container called name in list, or nil.
func containerNamed(list []corev1.Container, name string) *corev1.Container {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

// staleInitSecrets held the init containers' bash scripts before anvil ran
// them.
var staleInitSecrets = []string{"-init", "-config"}

// staleInitChecked holds the UIDs of the Gitea instances whose stale init
// Secrets this process has already cleaned up. Secret reads bypass the cache
// (see cache.go), so without it every reconcile would make two API calls
// that only matter once, after an upgrade.
var staleInitChecked sync.Map

// deleteStaleInitSecrets deletes the init script Secrets an earlier version
// of the operator created for this Gitea, once per Gitea and process.
func (r *GiteaReconciler) deleteStaleInitSecrets(ctx context.Context, gitea *hyperv1.Gitea) error {
	if _, done := staleInitChecked.Load(gitea.UID); done {
		return nil
	}
	if err := r.deleteInitSecrets(ctx, gitea); err != nil {
		return err
	}
	staleInitChecked.Store(gitea.UID, struct{}{})
	return nil
}

func (r *GiteaReconciler) deleteInitSecrets(ctx context.Context, gitea *hyperv1.Gitea) error {
	for _, suffix := range staleInitSecrets {
		s := &corev1.Secret{}
		err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + suffix, Namespace: gitea.Namespace}, s)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !metav1.IsControlledBy(s, gitea) {
			continue
		}
		if err := client.IgnoreNotFound(r.Delete(ctx, s)); err != nil {
			return err
		}
		log.FromContext(ctx).Info("deleted the init script Secret anvil replaced", "secret", s.Name)
	}
	return nil
}

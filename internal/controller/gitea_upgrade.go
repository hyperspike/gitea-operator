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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

const (
	// conditionImageApplied reports whether the StatefulSet is given
	// spec.image, or the pod is held on the image it last ran.
	conditionImageApplied = "ImageApplied"

	reasonImageCurrent        = "Applied"
	reasonImageDowngrade      = "ImageDowngrade"
	reasonUnsupportedUpgrade  = "UnsupportedUpgrade"
	reasonUpgradeBackup       = "BackingUp"
	reasonUpgradeBackupFailed = "UpgradeBackupFailed"

	// allowImageAnnotation, set on a Forge to the image it should run
	// (spec.image, or the default image when that is unset), lets that image through the downgrade and upgrade path checks. It
	// names the image so that, left behind, it can't let a later mistake
	// through.
	allowImageAnnotation = "hyperspike.io/allow-image"

	// Pre-upgrade Backups are labeled with the release they were taken
	// for, and annotated with the image they were taken from, so a retried
	// reconcile finds the one it created.
	upgradeToLabel        = "hyperspike.io/upgrade-to"
	upgradeFromAnnotation = "hyperspike.io/upgrade-from"
)

// Forgejo migrates a Gitea database up to Gitea 1.22, in releases up to
// Forgejo 10.0; later Forgejo releases upgrade from Forgejo 10.0.
// https://forgejo.org/docs/latest/admin/upgrade/
var (
	lastGiteaForForgejo  = forgeVersion{1, 22, 0}
	lastForgejoFromGitea = forgeVersion{10, 0, 0}
)

// guardImage decides whether the pod moves onto spec.image. A change that
// isn't safe yet (a downgrade, an upgrade path the forge doesn't support,
// or one whose pre-upgrade backup hasn't completed) holds the pod on the
// image it last ran, by setting spec.image to that in memory: everything
// built from the spec this reconcile (the StatefulSet, the anvil sidecar's
// variant) then matches the forge that's running. The held spec.image must
// never be stored: anything that writes the Forge's spec or metadata during
// the reconcile patches only what it changes (see upsertObject).
//
// A change the guard has released stays released: once the StatefulSet's
// template has the new image, the pod may already be migrating the
// database, and holding again (because the pre-upgrade Backup was deleted,
// or the allow-image annotation removed) would roll it back onto a
// database the old release can't read.
func (r *ForgeReconciler) guardImage(ctx context.Context, gitea *hyperv1.Forge) error {
	sts, err := r.forgeStatefulSet(ctx, gitea)
	if err != nil {
		return err
	}
	running := runningImage(gitea, sts)
	target := image(gitea)
	if running == "" || running == target {
		markGitea(gitea, conditionImageApplied, metav1.ConditionTrue, reasonImageCurrent, target+" is applied")
		return nil
	}
	if c := forgeContainer(sts); c != nil && c.Image == target {
		markGitea(gitea, conditionImageApplied, metav1.ConditionTrue, reasonImageCurrent,
			fmt.Sprintf("%s is applied, replacing %s", target, running))
		return nil
	}
	reason, msg, err := r.checkImageChange(ctx, gitea, running, target)
	if err != nil {
		return err
	}
	if reason == "" {
		markGitea(gitea, conditionImageApplied, metav1.ConditionTrue, reasonImageCurrent,
			fmt.Sprintf("%s is applied, replacing %s", target, running))
		return nil
	}
	if c := meta.FindStatusCondition(gitea.Status.Conditions, conditionImageApplied); c == nil || c.Reason != reason {
		kind := corev1.EventTypeWarning
		if reason == reasonUpgradeBackup {
			kind = corev1.EventTypeNormal
		}
		r.Recorder.Eventf(gitea, nil, kind, reason, "Upgrade", "%s", msg)
	}
	markGitea(gitea, conditionImageApplied, metav1.ConditionFalse, reason, msg)
	log.FromContext(ctx).Info("holding the forge on the image it runs", "running", running, "image", target, "reason", reason)
	gitea.Spec.Image = heldImage(running, gitea.Spec.Rootless)
	return nil
}

// checkImageChange returns why the pod can't move from running to target
// yet, or an empty reason when it can.
func (r *ForgeReconciler) checkImageChange(ctx context.Context, gitea *hyperv1.Forge, running, target string) (reason, msg string, err error) {
	fromSrc := runningVersion(gitea, running)
	from, fromOK := parseVersion(fromSrc)
	to, toOK := imageVersion(target)
	sameForge := isForgejo(running) == isForgejo(target)
	if gitea.Annotations[allowImageAnnotation] != forgeImage(gitea) {
		if reason, msg := upgradePath(running, target, from, fromOK, to, toOK); reason != "" {
			return reason, msg + fmt.Sprintf("; to run it anyway, annotate the Forge %s=%s", allowImageAnnotation, forgeImage(gitea)), nil
		}
	}
	if sameForge && sameRelease(fromSrc, imageTag(target)) {
		// The same release (another registry, a digest, rootless): no
		// migration runs, so there's nothing to back up for.
		return "", "", nil
	}
	if !upgradeBackupEnabled(gitea) {
		return "", "", nil
	}
	return r.preUpgradeBackup(ctx, gitea, running, target, to, toOK)
}

// upgradePath returns why the forge can't migrate its database from running
// to target, or an empty reason when it can or the versions aren't known.
func upgradePath(running, target string, from forgeVersion, fromOK bool, to forgeVersion, toOK bool) (reason, msg string) {
	fromForgejo, toForgejo := isForgejo(running), isForgejo(target)
	switch {
	case fromForgejo && !toForgejo:
		return reasonUnsupportedUpgrade, fmt.Sprintf(
			"the forge runs Forgejo (%s), and Gitea (%s) can't read a Forgejo database", running, target)
	case !fromForgejo && toForgejo:
		switch {
		case !fromOK || !toOK:
			return reasonUnsupportedUpgrade, fmt.Sprintf(
				"can't tell whether Forgejo %s can migrate the database of Gitea %s: both need versioned tags", target, running)
		case lastGiteaForForgejo.minorLess(from):
			return reasonUnsupportedUpgrade, fmt.Sprintf(
				"Forgejo migrates Gitea databases up to Gitea %s, and the forge runs Gitea %s", lastGiteaForForgejo, from)
		case lastForgejoFromGitea.minorLess(to):
			return reasonUnsupportedUpgrade, fmt.Sprintf(
				"Forgejo %s can't migrate a Gitea database: move to Forgejo %s first, then to %s", to, lastForgejoFromGitea, to)
		}
	// A tag naming fewer parts (forgejo:17, gitea:1.27) floats to the
	// newest release it matches, so it's compared on the parts it names.
	case fromOK && toOK && to.less(from.truncate(releaseParts(imageTag(target)))):
		return reasonImageDowngrade, fmt.Sprintf(
			"%s is older than %s, the release the forge last ran, and forges can't migrate their database back; "+
				"restore a backup into a new Forge to go back", target, from)
	}
	return "", ""
}

// sameRelease reports whether two versions name the same final release.
// A pre-release or development build may lack migrations its release has,
// and a floating tag may name a newer patch release.
func sameRelease(a, b string) bool {
	va, _, finalA, okA := parseRelease(a)
	vb, _, finalB, okB := parseRelease(b)
	return okA && okB && finalA && finalB && va == vb
}

// releaseParts returns how many of major, minor and patch a version names.
func releaseParts(s string) int {
	_, parts, _, _ := parseRelease(s)
	return parts
}

// full returns major.minor.patch.
func (v forgeVersion) full() string { return fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch) }

// minorLess compares major and minor versions only, for limits that hold
// for every patch release.
func (v forgeVersion) minorLess(o forgeVersion) bool {
	return forgeVersion{v.major, v.minor, 0}.less(forgeVersion{o.major, o.minor, 0})
}

// upgradeBackupEnabled reports whether a change of image waits for a backup:
// spec.backup is set and spec.upgrade.backup isn't false.
func upgradeBackupEnabled(gitea *hyperv1.Forge) bool {
	if gitea.Spec.Backup == nil {
		return false
	}
	u := gitea.Spec.Upgrade
	return u == nil || u.Backup == nil || *u.Backup
}

// preUpgradeBackup finds or creates the Backup taken before moving from
// running to target, and returns why the upgrade waits on it, or an empty
// reason once it completed. A failed one holds the upgrade until it's
// deleted, which takes another, or spec.upgrade.backup is set to false.
func (r *ForgeReconciler) preUpgradeBackup(ctx context.Context, gitea *hyperv1.Forge, running, target string,
	to forgeVersion, toOK bool) (reason, msg string, err error) {
	if gitea.Status.Backup == nil || gitea.Status.Backup.Bucket == "" {
		return reasonUpgradeBackup, "waiting for the backup bucket before backing up for the upgrade to " + target, nil
	}
	key := upgradeKey(target, to, toOK)
	backups, err := r.instanceBackups(ctx, gitea)
	if err != nil {
		return "", "", err
	}
	for _, b := range backups {
		if b.Labels[upgradeToLabel] != key || b.Annotations[upgradeFromAnnotation] != running || !b.DeletionTimestamp.IsZero() {
			continue
		}
		switch b.Status.Phase {
		case hyperv1.BackupCompleted:
			return "", "", nil
		case hyperv1.BackupFailed:
			return reasonUpgradeBackupFailed, fmt.Sprintf(
				"Backup %s, taken before upgrading to %s, failed: %s; delete it to take another, or set spec.upgrade.backup to false",
				b.Name, target, b.Status.Message), nil
		default:
			return reasonUpgradeBackup, fmt.Sprintf(
				"waiting for Backup %s to complete before upgrading to %s; if the forge isn't running, set spec.upgrade.backup to false",
				b.Name, target), nil
		}
	}
	name, err := r.createUpgradeBackup(ctx, gitea, running, key)
	if err != nil {
		return "", "", err
	}
	return reasonUpgradeBackup, fmt.Sprintf("waiting for Backup %s to complete before upgrading to %s", name, target), nil
}

// createUpgradeBackup creates the pre-upgrade Backup, named
// <name>-pre-upgrade-<version>, or with the time added when an older Backup
// has that name.
func (r *ForgeReconciler) createUpgradeBackup(ctx context.Context, gitea *hyperv1.Forge, running, key string) (string, error) {
	name := gitea.Name + "-pre-upgrade-" + key
	for _, n := range []string{name, name + "-" + r.now().UTC().Format("20060102-150405")} {
		backup := &hyperv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Name:        n,
				Namespace:   gitea.Namespace,
				Labels:      map[string]string{backupInstanceLabel: gitea.Name, upgradeToLabel: key},
				Annotations: map[string]string{upgradeFromAnnotation: running},
			},
			Spec: hyperv1.BackupSpec{Instance: hyperv1.InstanceType{Name: gitea.Name}},
		}
		// Not owned by the Forge, and not labeled scheduled: like a Backup
		// created by hand, it outlives the Forge and spec.backup.keep.
		err := r.Create(ctx, backup)
		if apierrors.IsAlreadyExists(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		r.Recorder.Eventf(gitea, backup, corev1.EventTypeNormal, "Creating",
			"BackupCreate", "Backup %s created before upgrading from %s", n, running)
		return n, nil
	}
	return "", fmt.Errorf("pre-upgrade Backup %s already exists", name)
}

// upgradeKey names the release a pre-upgrade backup is for, in a form fit
// for an object name and a label value: the version, or for a tag without
// one, a hash of the image.
func upgradeKey(target string, to forgeVersion, toOK bool) string {
	if toOK {
		return to.full()
	}
	sum := sha256.Sum256([]byte(target))
	return hex.EncodeToString(sum[:])[:10]
}

// forgeStatefulSet reads the forge's StatefulSet from the API server, not
// the cache: guardImage decides from its template whether an upgrade was
// released, and a cached copy from before this reconcile's last update
// would hold it again. Nil when there's none.
func (r *ForgeReconciler) forgeStatefulSet(ctx context.Context, gitea *hyperv1.Forge) (*appsv1.StatefulSet, error) {
	var reader client.Reader = r.Client
	if r.APIReader != nil {
		reader = r.APIReader
	}
	sts := &appsv1.StatefulSet{}
	err := reader.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, sts)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return sts, nil
}

// runningImage returns the image the forge's pod last ran ready:
// status.image, or for a forge that hasn't recorded one, the image of its
// StatefulSet while that runs ready. Empty means no pod has run, and the
// first image needs no guard.
func runningImage(gitea *hyperv1.Forge, sts *appsv1.StatefulSet) string {
	if gitea.Status.Image != "" {
		return gitea.Status.Image
	}
	c := forgeContainer(sts)
	if c == nil || !stsUp(sts) {
		return ""
	}
	// Recorded for the status write at the end of the reconcile. A
	// pre-upgrade Backup carries this image in its upgrade-from
	// annotation, so it doesn't depend on that write landing first.
	gitea.Status.Image = c.Image
	return c.Image
}

// runningVersion returns the release of the running image: status.version
// when it's for that image, else its tag.
func runningVersion(gitea *hyperv1.Forge, running string) string {
	if gitea.Status.Image == running && gitea.Status.Version != "" {
		if _, ok := parseVersion(gitea.Status.Version); ok {
			return gitea.Status.Version
		}
	}
	return imageTag(running)
}

// heldImage returns the spec.image that deploys running: image() adds the
// -rootless suffix back when the forge is rootless.
func heldImage(running string, rootless bool) string {
	if rootless || strings.Contains(running, "@") {
		return running
	}
	return strings.TrimSuffix(running, "-rootless")
}

func forgeContainer(sts *appsv1.StatefulSet) *corev1.Container {
	if sts == nil {
		return nil
	}
	for i, c := range sts.Spec.Template.Spec.Containers {
		if c.Name == Gitea {
			return &sts.Spec.Template.Spec.Containers[i]
		}
	}
	return nil
}

// recordImage records in status.image the image the pod runs, once it's
// ready on the StatefulSet's current template, and the version its tag
// names; recordAPIVersion refines that once the API answers. A cached
// StatefulSet that predates this reconcile's update still has the old
// image in its template, so nothing is recorded early.
func (r *ForgeReconciler) recordImage(ctx context.Context, gitea *hyperv1.Forge) error {
	sts := &appsv1.StatefulSet{}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, sts); err != nil {
		return client.IgnoreNotFound(err)
	}
	c := forgeContainer(sts)
	if c == nil || c.Image != image(gitea) || !stsUp(sts) {
		return nil
	}
	// runningImage may have recorded the image already, without a version.
	if gitea.Status.Image == c.Image && gitea.Status.Version != "" {
		return nil
	}
	if prev := gitea.Status.Image; prev != "" && prev != c.Image {
		r.Recorder.Eventf(gitea, sts, corev1.EventTypeNormal, "Upgraded", "Upgrade",
			"The forge runs %s, replacing %s", c.Image, prev)
	}
	gitea.Status.Image = c.Image
	gitea.Status.Version = ""
	if v, ok := imageVersion(c.Image); ok {
		gitea.Status.Version = v.full()
	}
	return nil
}

// recordAPIVersion records the version the forge's API reports, for images
// whose tag doesn't name one final release (latest, nightly, 1.27, an rc).
// A tag that does is the release the pod runs, so the API isn't asked. A
// floating tag can move to another release when the pod restarts, so its
// version is asked again on each reconcile. A forge that requires signing
// in may not answer; the tag's version stays.
func (r *ForgeReconciler) recordAPIVersion(ctx context.Context, gitea *hyperv1.Forge) {
	if gitea.Status.Image != image(gitea) {
		return
	}
	if _, _, final, _ := parseRelease(imageTag(gitea.Status.Image)); final {
		return
	}
	v, err := r.apiVersion(ctx, gitea)
	if err != nil {
		log.FromContext(ctx).V(1).Info("can't read the forge's version from its API", "error", err.Error())
		return
	}
	if _, ok := parseVersion(v); ok {
		gitea.Status.Version = v
	}
}

// apiVersion returns the version the forge's /api/v1/version reports.
func (r *ForgeReconciler) apiVersion(ctx context.Context, gitea *hyperv1.Forge) (string, error) {
	httpClient, err := r.httpClient(ctx, gitea)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL(gitea)+"/api/v1/version", nil)
	if err != nil {
		return "", err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET /api/v1/version: %s", resp.Status)
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil {
		return "", err
	}
	return body.Version, nil
}

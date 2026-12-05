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
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

const (
	gitea1273   = "gitea/gitea:1.27.3"
	gitea1280   = "gitea/gitea:1.28.0"
	upgradeNS   = "forge"
	upgradeName = "git"
	version1273 = "1.27.3"
)

func TestUpgradePath(t *testing.T) {
	const (
		gitea   = "gitea/gitea:"
		forgejo = "codeberg.org/forgejo/forgejo:"
	)
	for _, tc := range []struct {
		from, to string
		want     string
	}{
		{gitea + version1273, gitea + "1.28.0", ""},
		{gitea + "1.20.0", gitea + version1273, ""},
		{gitea + version1273, gitea + "1.27.4-rootless", ""},
		{gitea + version1273, gitea + "1.27.2", reasonImageDowngrade},
		{gitea + version1273, gitea + "1.26.0", reasonImageDowngrade},
		{forgejo + "12.0.1", forgejo + "11.0.4", reasonImageDowngrade},
		{forgejo + "11.0.1", forgejo + "13.0.0", ""},
		// Unknown versions can't be compared: the backup is the guard.
		{gitea + version1273, gitea + "latest", ""},
		{gitea + "latest", gitea + "1.20.0", ""},
		{forgejo + "11.0.0", gitea + version1273, reasonUnsupportedUpgrade},
		{gitea + "1.21.11", forgejo + "10.0.3", ""},
		{gitea + "1.22.6", forgejo + "10.0.0", ""},
		{gitea + "1.23.0", forgejo + "10.0.0", reasonUnsupportedUpgrade},
		{gitea + "1.22.6", forgejo + "11.0.0", reasonUnsupportedUpgrade},
		{gitea + "latest", forgejo + "10.0.0", reasonUnsupportedUpgrade},
		// Floating tags name the newest release they match.
		{forgejo + "17.0.2", forgejo + "17", ""},
		{gitea + version1273, gitea + "1.27", ""},
		{gitea + version1273, gitea + "1.27-rootless", ""},
		{gitea + version1273, gitea + "1.26", reasonImageDowngrade},
		{forgejo + "17.0.2", forgejo + "16", reasonImageDowngrade},
	} {
		from, fromOK := imageVersion(tc.from)
		to, toOK := imageVersion(tc.to)
		got, _ := upgradePath(tc.from, tc.to, from, fromOK, to, toOK)
		if got != tc.want {
			t.Errorf("upgradePath(%s, %s) = %q, want %q", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestHeldImage(t *testing.T) {
	for _, tc := range []struct {
		running  string
		rootless bool
		want     string
	}{
		{gitea1273, false, gitea1273},
		{"gitea/gitea:1.27.3-rootless", true, "gitea/gitea:1.27.3-rootless"},
		{"gitea/gitea:1.27.3-rootless", false, gitea1273},
		{"gitea/gitea@sha256:abc", false, "gitea/gitea@sha256:abc"},
	} {
		if got := heldImage(tc.running, tc.rootless); got != tc.want {
			t.Errorf("heldImage(%s, %t) = %s, want %s", tc.running, tc.rootless, got, tc.want)
		}
		g := &hyperv1.Forge{Spec: hyperv1.ForgeSpec{Image: heldImage(tc.running, tc.rootless), Rootless: tc.rootless}}
		if got := image(g); tc.want == tc.running && got != tc.running {
			t.Errorf("held %s deploys %s", tc.running, got)
		}
	}
}

type upgradeEnv struct {
	r   *ForgeReconciler
	c   client.Client
	rec *events.FakeRecorder
}

func newUpgradeEnv(t *testing.T, objs ...client.Object) *upgradeEnv {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := hyperv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	rec := events.NewFakeRecorder(20)
	return &upgradeEnv{
		r: &ForgeReconciler{Client: c, Scheme: scheme, Recorder: rec,
			Clock: clocktesting.NewFakeClock(time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC))},
		c:   c,
		rec: rec,
	}
}

func upgradeForge(img, running string, backup bool) *hyperv1.Forge {
	g := &hyperv1.Forge{
		ObjectMeta: metav1.ObjectMeta{Name: upgradeName, Namespace: upgradeNS},
		Spec:       hyperv1.ForgeSpec{Image: img},
		Status:     hyperv1.ForgeStatus{Image: running},
	}
	if backup {
		g.Spec.Backup = &hyperv1.GiteaBackupSpec{}
		g.Status.Backup = &hyperv1.GiteaBackupStatus{Bucket: "bucket"}
	}
	return g
}

func imageApplied(t *testing.T, g *hyperv1.Forge) *metav1.Condition {
	t.Helper()
	c := meta.FindStatusCondition(g.Status.Conditions, conditionImageApplied)
	if c == nil {
		t.Fatal("no ImageApplied condition")
	}
	return c
}

// TestGuardImageFirst: first image.
func TestGuardImageFirst(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t)
	g := upgradeForge(gitea1273, "", true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue || g.Spec.Image != gitea1273 {
		t.Errorf("condition %v, image %s", c, g.Spec.Image)
	}
}

// TestGuardImageDowngrade: downgrade held, then allowed.
func TestGuardImageDowngrade(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t)
	g := upgradeForge("gitea/gitea:1.26.1", gitea1273, false)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Reason != reasonImageDowngrade || g.Spec.Image != gitea1273 {
		t.Errorf("condition %v, image %s", c, g.Spec.Image)
	}
	if len(env.rec.Events) != 1 {
		t.Errorf("%d events, want a warning", len(env.rec.Events))
	}
	// Held again: no second warning.
	conds := g.Status.Conditions
	g = upgradeForge("gitea/gitea:1.26.1", gitea1273, false)
	g.Status.Conditions = conds
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if len(env.rec.Events) != 1 {
		t.Errorf("%d events, want no second warning", len(env.rec.Events))
	}
	// An annotation naming another image doesn't let this one through.
	g = upgradeForge("gitea/gitea:1.26.1", gitea1273, false)
	g.Annotations = map[string]string{allowImageAnnotation: "gitea/gitea:1.25.0"}
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if g.Spec.Image != gitea1273 {
		t.Errorf("image %s, want held", g.Spec.Image)
	}
	g = upgradeForge("gitea/gitea:1.26.1", gitea1273, false)
	g.Annotations = map[string]string{allowImageAnnotation: "gitea/gitea:1.26.1"}
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue || g.Spec.Image != "gitea/gitea:1.26.1" {
		t.Errorf("condition %v, image %s", c, g.Spec.Image)
	}
}

// TestGuardImageStatusVersion: status.version decides over the tag.
func TestGuardImageStatusVersion(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t)
	g := upgradeForge(gitea1273, "gitea/gitea:latest", false)
	g.Status.Version = "1.28.1"
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Reason != reasonImageDowngrade {
		t.Errorf("condition %v, want a downgrade from 1.28.1", c)
	}
}

// TestGuardImageBackup: backs up first.
func TestGuardImageBackup(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t)
	g := upgradeForge(gitea1280, gitea1273, true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Reason != reasonUpgradeBackup || g.Spec.Image != gitea1273 {
		t.Fatalf("condition %v, image %s", c, g.Spec.Image)
	}
	b := &hyperv1.Backup{}
	key := types.NamespacedName{Name: "git-pre-upgrade-1.28.0", Namespace: upgradeNS}
	if err := env.c.Get(ctx, key, b); err != nil {
		t.Fatal(err)
	}
	if b.Labels[backupScheduledLabel] != "" || b.Labels[backupInstanceLabel] != upgradeName ||
		b.Annotations[upgradeFromAnnotation] != gitea1273 {
		t.Errorf("backup labels %v annotations %v", b.Labels, b.Annotations)
	}

	// A retried reconcile finds it.
	g = upgradeForge(gitea1280, gitea1273, true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	list := &hyperv1.BackupList{}
	if err := env.c.List(ctx, list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("%d Backups, want 1", len(list.Items))
	}

	b.Status.Phase = hyperv1.BackupFailed
	b.Status.Message = "disk full"
	if err := env.c.Update(ctx, b); err != nil {
		t.Fatal(err)
	}
	g = upgradeForge(gitea1280, gitea1273, true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Reason != reasonUpgradeBackupFailed || g.Spec.Image != gitea1273 {
		t.Fatalf("condition %v, image %s", c, g.Spec.Image)
	}

	b.Status.Phase = hyperv1.BackupCompleted
	if err := env.c.Update(ctx, b); err != nil {
		t.Fatal(err)
	}
	g = upgradeForge(gitea1280, gitea1273, true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue || g.Spec.Image != gitea1280 {
		t.Errorf("condition %v, image %s", c, g.Spec.Image)
	}
}

// TestGuardImageOtherBackup: a Backup from another image doesn't count.
func TestGuardImageOtherBackup(t *testing.T) {
	ctx := context.Background()
	old := &hyperv1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name: "git-pre-upgrade-1.28.0", Namespace: upgradeNS,
			Labels:      map[string]string{backupInstanceLabel: upgradeName, upgradeToLabel: "1.28.0"},
			Annotations: map[string]string{upgradeFromAnnotation: "gitea/gitea:1.26.0"},
		},
		Spec:   hyperv1.BackupSpec{Instance: hyperv1.InstanceType{Name: upgradeName}},
		Status: hyperv1.BackupStatus{Phase: hyperv1.BackupCompleted},
	}
	env := newUpgradeEnv(t, old)
	g := upgradeForge(gitea1280, gitea1273, true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Reason != reasonUpgradeBackup {
		t.Fatalf("condition %v", c)
	}
	b := &hyperv1.Backup{}
	key := types.NamespacedName{Name: "git-pre-upgrade-1.28.0-20261204-100000", Namespace: upgradeNS}
	if err := env.c.Get(ctx, key, b); err != nil {
		t.Fatal(err)
	}
}

// TestGuardImageNoBackup: no backup.
func TestGuardImageNoBackup(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t)
	g := upgradeForge(gitea1280, gitea1273, true)
	g.Spec.Upgrade = &hyperv1.ForgeUpgradeSpec{Backup: new(false)}
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue || g.Spec.Image != gitea1280 {
		t.Errorf("condition %v, image %s", c, g.Spec.Image)
	}
}

// TestGuardImageSameRelease: same release needs no backup.
func TestGuardImageSameRelease(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t)
	g := upgradeForge("mirror.example.com/gitea:1.27.3", gitea1273, true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue {
		t.Errorf("condition %v", c)
	}
}

func TestSameRelease(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{version1273, version1273, true},
		{version1273, "v1.27.3-rootless", true},
		{"11.0.1+gitea-1.22.0", "11.0.1", true},
		{"1.28.0+dev-40-gabc", "1.28.0", false},
		{"1.28.0-rc1", "1.28.0", false},
		{"1.27", version1273, false},
		{"latest", "latest", false},
	} {
		if got := sameRelease(tc.a, tc.b); got != tc.want {
			t.Errorf("sameRelease(%s, %s) = %t, want %t", tc.a, tc.b, got, tc.want)
		}
	}
}

// TestGuardImagePreRelease: a development build backs up before its release.
func TestGuardImagePreRelease(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t)
	g := upgradeForge(gitea1280, "gitea/gitea:nightly", true)
	g.Status.Version = "1.28.0+dev-40-gabc"
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Reason != reasonUpgradeBackup {
		t.Errorf("condition %v, want a backup first", c)
	}
}

// TestGuardImageReleased: once the StatefulSet has the new image, the
// upgrade isn't held again, though its backup is gone.
func TestGuardImageReleased(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t, upgradeSts(gitea1280, false))
	g := upgradeForge(gitea1280, gitea1273, true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue || g.Spec.Image != gitea1280 {
		t.Errorf("condition %v, image %s", c, g.Spec.Image)
	}
	list := &hyperv1.BackupList{}
	if err := env.c.List(ctx, list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Errorf("%d Backups, want none", len(list.Items))
	}
}

// TestGuardImageSeeded: seeded from the StatefulSet.
func TestGuardImageSeeded(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t, upgradeSts(gitea1273, true))
	g := upgradeForge("gitea/gitea:1.26.0", "", false)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Reason != reasonImageDowngrade || g.Status.Image != gitea1273 {
		t.Errorf("condition %v, status.image %s", c, g.Status.Image)
	}
}

// TestGuardImageStsNotUp: a StatefulSet that isn't up isn't the running image.
func TestGuardImageStsNotUp(t *testing.T) {
	ctx := context.Background()
	env := newUpgradeEnv(t, upgradeSts(gitea1273, false))
	g := upgradeForge("gitea/gitea:1.26.0", "", false)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue {
		t.Errorf("condition %v", c)
	}
}

func upgradeSts(img string, up bool) *appsv1.StatefulSet {
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: upgradeName, Namespace: upgradeNS, Generation: 2},
		Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: Gitea, Image: img}},
		}}},
	}
	if up {
		sts.Status = appsv1.StatefulSetStatus{ObservedGeneration: 2, UpdatedReplicas: 1, ReadyReplicas: 1}
	}
	return sts
}

func TestRecordImage(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		sts     string
		up      bool
		want    string
		version string
	}{
		{"ready on the new image", gitea1280, true, gitea1280, "1.28.0"},
		{"not ready yet", gitea1280, false, gitea1273, version1273},
		// A cached StatefulSet from before this reconcile updated it.
		{"template not updated", gitea1273, true, gitea1273, version1273},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newUpgradeEnv(t, upgradeSts(tc.sts, tc.up))
			g := upgradeForge(gitea1280, gitea1273, false)
			g.Status.Version = version1273
			if err := env.r.recordImage(ctx, g); err != nil {
				t.Fatal(err)
			}
			if g.Status.Image != tc.want || g.Status.Version != tc.version {
				t.Errorf("status image %s version %s, want %s %s", g.Status.Image, g.Status.Version, tc.want, tc.version)
			}
		})
	}

	// Seeded by runningImage without a version: the tag's is recorded.
	env := newUpgradeEnv(t, upgradeSts(gitea1273, true))
	g := upgradeForge(gitea1273, gitea1273, false)
	if err := env.r.recordImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if g.Status.Version != version1273 || len(env.rec.Events) != 0 {
		t.Errorf("version %q, %d events; want 1.27.3 and no Upgraded event", g.Status.Version, len(env.rec.Events))
	}
}

// TestGuardImageDefault: a Forge without spec.image is guarded on the
// default image it would run, which an operator upgrade or
// --image-registry changes.
func TestGuardImageDefault(t *testing.T) {
	ctx := context.Background()
	if defaultForgeImage != gitea1273 {
		t.Skipf("written for a %s default", gitea1273)
	}

	// A default older than the running release is a downgrade: held, and
	// the annotation names the default image.
	env := newUpgradeEnv(t)
	g := upgradeForge("", gitea1280, false)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	c := imageApplied(t, g)
	if c.Reason != reasonImageDowngrade || image(g) != gitea1280 {
		t.Fatalf("condition %v, image %s", c, image(g))
	}
	if !strings.Contains(c.Message, allowImageAnnotation+"="+gitea1273) {
		t.Errorf("message %q doesn't name the default image to allow", c.Message)
	}
	g = upgradeForge("", gitea1280, false)
	g.Annotations = map[string]string{allowImageAnnotation: gitea1273}
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue || g.Spec.Image != "" || image(g) != gitea1273 {
		t.Errorf("condition %v, spec.image %q, image %s", c, g.Spec.Image, image(g))
	}

	// A newer default backs up first.
	env = newUpgradeEnv(t)
	g = upgradeForge("", "gitea/gitea:1.26.1", true)
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Reason != reasonUpgradeBackup || image(g) != "gitea/gitea:1.26.1" {
		t.Fatalf("condition %v, image %s", c, image(g))
	}
	key := types.NamespacedName{Name: "git-pre-upgrade-1.27.3", Namespace: upgradeNS}
	if err := env.c.Get(ctx, key, &hyperv1.Backup{}); err != nil {
		t.Fatal(err)
	}

	// Moving the same release onto a mirror needs no backup.
	old := ImageRegistry
	t.Cleanup(func() { ImageRegistry = old })
	if err := SetImageRegistry("registry.internal/mirror"); err != nil {
		t.Fatal(err)
	}
	env = newUpgradeEnv(t)
	g = upgradeForge("", gitea1273, true)
	g.Status.Version = version1273
	if err := env.r.guardImage(ctx, g); err != nil {
		t.Fatal(err)
	}
	if c := imageApplied(t, g); c.Status != metav1.ConditionTrue || image(g) != "registry.internal/mirror/"+gitea1273 {
		t.Errorf("condition %v, image %s", c, image(g))
	}
	list := &hyperv1.BackupList{}
	if err := env.c.List(ctx, list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Errorf("%d Backups, want none for the same release", len(list.Items))
	}
}

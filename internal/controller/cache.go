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
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"
	klabels "k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// dataHashAnnotation holds, on cached Secrets only, a hash of the data the
// cache dropped, so watches can still tell a data change from a metadata
// one. It is never written to the API server.
const dataHashAnnotation = "forge-operator.hyperspike.io/cached-data-hash"

// CacheOptions are the manager cache's settings for the kinds the operator
// watches but whose contents it doesn't keep: Secrets and ConfigMaps are
// watched in every namespace the operator watches (owned ones for drift, and
// Secrets a spec references for credential changes), so caching their data
// would hold every Secret and ConfigMap in the cluster in memory. The cache
// keeps only their metadata, and reads of them go to the API server (see
// UncachedObjects). Managed fields are dropped from everything cached.
func CacheOptions(opts cache.Options) cache.Options {
	opts.DefaultTransform = cache.TransformStripManagedFields()
	if opts.ByObject == nil {
		opts.ByObject = map[client.Object]cache.ByObject{}
	}
	opts.ByObject[&corev1.Secret{}] = cache.ByObject{Transform: stripSecret}
	opts.ByObject[&corev1.ConfigMap{}] = cache.ByObject{Transform: stripConfigMap}
	// The only Pods watched are Ephemeral Runners' runner pods, so a
	// finished one is removed at once; the label keeps the informer from
	// caching every pod in the cluster. A watch on other pods needs this
	// widened.
	opts.ByObject[&corev1.Pod{}] = cache.ByObject{
		Label: klabels.SelectorFromSet(klabels.Set{runnerModeLabel: runnerModeValue}),
	}
	return opts
}

// UncachedObjects are read from the API server instead of the cache:
// Secrets and ConfigMaps, whose cached copies carry no data, Pods, which
// are read rarely and would otherwise be cached cluster-wide, and
// ServiceAccounts, which one Gitea reconcile reads and updates several times
// (annotations, object storage role, backup and restore grants), so a cached
// read could return the version before the previous update and conflict.
// Namespaces are read only for a WoodpeckerAgent's pipeline namespace, so
// the operator needs no right to list and watch them all.
func UncachedObjects() []client.Object {
	return []client.Object{&corev1.Secret{}, &corev1.ConfigMap{}, &corev1.Pod{}, &corev1.ServiceAccount{}, &corev1.Namespace{}}
}

// stripSecret replaces a Secret's data with its hash.
func stripSecret(obj any) (any, error) {
	s, ok := obj.(*corev1.Secret)
	if !ok {
		return obj, nil
	}
	// The informer may transform an object it already transformed; the
	// annotation never comes from the API server, so it marks one.
	if _, done := s.Annotations[dataHashAnnotation]; done {
		return s, nil
	}
	s.ManagedFields = nil
	ann := maps.Clone(s.Annotations)
	if ann == nil {
		ann = map[string]string{}
	}
	ann[dataHashAnnotation] = hashSecretData(s.Data)
	s.Annotations = ann
	s.Data, s.StringData = nil, nil
	return s, nil
}

// stripConfigMap drops a ConfigMap's data. Nothing watches it for changes.
func stripConfigMap(obj any) (any, error) {
	cm, ok := obj.(*corev1.ConfigMap)
	if !ok {
		return obj, nil
	}
	cm.ManagedFields = nil
	cm.Data, cm.BinaryData = nil, nil
	return cm, nil
}

// hashSecretData hashes data in key order.
func hashSecretData(data map[string][]byte) string {
	h := sha256.New()
	for _, k := range slices.Sorted(maps.Keys(data)) {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write(data[k])
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// secretDataHash is the hash of a Secret's data, taken from the annotation
// the cache leaves in place of it when present.
func secretDataHash(s *corev1.Secret) string {
	if h, ok := s.Annotations[dataHashAnnotation]; ok {
		return h
	}
	return hashSecretData(s.Data)
}

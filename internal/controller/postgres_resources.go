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
	"encoding/json"

	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// Unset, each Postgres instance requests defaultPostgresRequests and is
// limited to defaultPostgresLimits.
var (
	defaultPostgresRequests = corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("10m"),
		corev1.ResourceMemory: resource.MustParse("128Mi"),
	}
	defaultPostgresLimits = corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("1500m"),
		corev1.ResourceMemory: resource.MustParse("1280Mi"),
	}
)

// postgresResourcesHashKey is an annotation on the Postgresql holding a hash
// of the resources the operator last wrote. Comparing it, rather than the
// live spec, keeps a Zalando CRD that prunes a field (older ones lack
// hugepages) or an operator that rewrites a value from causing an update on
// every reconcile.
const postgresResourcesHashKey = "hyperspike.io/resources-hash"

// postgresResources is spec.postgres.resources, or the requests and limits
// the operator has always given each Postgres instance.
func postgresResources(gitea *hyperv1.Gitea) corev1.ResourceRequirements {
	if r := gitea.Spec.Postgres.Resources; r != nil {
		return *r.DeepCopy()
	}
	return corev1.ResourceRequirements{
		Requests: defaultPostgresRequests.DeepCopy(),
		Limits:   defaultPostgresLimits.DeepCopy(),
	}
}

// zalandoResources converts requirements to the Zalando operator's form,
// which has room for cpu, memory and hugepages only. The Zalando operator
// fills a cpu or memory request or limit left out with its own default
// (100m/100Mi requests, 1/500Mi limits), which can conflict with the value
// that was given, e.g. a 1Gi request under a 500Mi limit. One left out is
// instead the operator's default, raised to the request or lowered to the
// limit given.
func zalandoResources(r corev1.ResourceRequirements) *zalandov1.Resources {
	req, lim := r.Requests.DeepCopy(), r.Limits.DeepCopy()
	if req == nil {
		req = corev1.ResourceList{}
	}
	if lim == nil {
		lim = corev1.ResourceList{}
	}
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		rq, hasReq := req[name]
		lm, hasLim := lim[name]
		switch {
		case hasReq && !hasLim:
			lm = defaultPostgresLimits[name]
			if rq.Cmp(lm) > 0 {
				lm = rq
			}
			lim[name] = lm
		case !hasReq && hasLim:
			rq = defaultPostgresRequests[name]
			if rq.Cmp(lm) > 0 {
				rq = lm
			}
			req[name] = rq
		}
	}
	return &zalandov1.Resources{
		ResourceRequests: zalandoDescription(req),
		ResourceLimits:   zalandoDescription(lim),
	}
}

func zalandoDescription(l corev1.ResourceList) zalandov1.ResourceDescription {
	get := func(name corev1.ResourceName) *string {
		q, ok := l[name]
		if !ok {
			return nil
		}
		return new(q.String())
	}
	return zalandov1.ResourceDescription{
		CPU:          get(corev1.ResourceCPU),
		Memory:       get(corev1.ResourceMemory),
		HugePages2Mi: get(corev1.ResourceHugePagesPrefix + "2Mi"),
		HugePages1Gi: get(corev1.ResourceHugePagesPrefix + "1Gi"),
	}
}

// zalandoResourcesHash hashes the resources the operator gives a Postgresql.
func zalandoResourcesHash(r *zalandov1.Resources) string {
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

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
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// postgresResources is spec.postgres.resources, or the requests and limits
// the operator has always given each Postgres instance.
func postgresResources(gitea *hyperv1.Gitea) corev1.ResourceRequirements {
	if r := gitea.Spec.Postgres.Resources; r != nil {
		return *r.DeepCopy()
	}
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("10m"),
			corev1.ResourceMemory: resource.MustParse("128Mi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("1500m"),
			corev1.ResourceMemory: resource.MustParse("1280Mi"),
		},
	}
}

// zalandoResources converts requirements to the Zalando operator's form,
// which has room for cpu, memory and hugepages only.
func zalandoResources(r corev1.ResourceRequirements) *zalandov1.Resources {
	return &zalandov1.Resources{
		ResourceRequests: zalandoDescription(r.Requests),
		ResourceLimits:   zalandoDescription(r.Limits),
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

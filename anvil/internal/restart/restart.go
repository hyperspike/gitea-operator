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

// Package restart restarts the forge this sidecar runs next to, so it reloads
// login sources whose provider settings anvil changed in its database.
package restart

import (
	"context"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// DefaultDelay gathers the changes from several Auths reconciled together
// into one restart.
const DefaultDelay = 10 * time.Second

// maxAttempts bounds retries of a failed delete.
const maxAttempts = 5

// PodRestarter restarts the forge by deleting its pod, which the StatefulSet
// recreates. anvil runs in that pod, so it restarts too, after its database
// writes are done. Requests within Delay of each other cause one restart.
type PodRestarter struct {
	Client client.Client
	Pod    types.NamespacedName
	Delay  time.Duration

	mu      sync.Mutex
	pending *time.Timer
	reasons []string
}

// Restart schedules a restart; reason names what needs it, for the log.
func (p *PodRestarter) Restart(reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reasons = append(p.reasons, reason)
	if p.pending == nil {
		p.pending = time.AfterFunc(p.Delay, func() { p.fire(1) })
	}
}

func (p *PodRestarter) fire(attempt int) {
	logger := ctrl.Log.WithName("restart")
	p.mu.Lock()
	reasons := p.reasons
	p.mu.Unlock()

	logger.Info("restarting the forge to load changed login sources", "pod", p.Pod.String(), "sources", reasons)
	pod := &corev1.Pod{}
	pod.Name, pod.Namespace = p.Pod.Name, p.Pod.Namespace
	err := client.IgnoreNotFound(p.Client.Delete(context.Background(), pod))

	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil && attempt < maxAttempts {
		logger.Error(err, "failed to delete the forge pod, retrying", "attempt", attempt)
		p.pending = time.AfterFunc(p.Delay, func() { p.fire(attempt + 1) })
		return
	}
	if err != nil {
		logger.Error(err, "giving up restarting the forge; restart its pod to load changed login sources",
			"pod", p.Pod.String(), "sources", reasons)
	}
	p.pending = nil
	p.reasons = nil
}

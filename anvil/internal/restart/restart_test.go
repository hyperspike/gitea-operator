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

package restart

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestRestartDeletesThePodOnceForSeveralRequests(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "git-0", Namespace: "default"}}
	var deletes atomic.Int32
	c := fake.NewClientBuilder().WithObjects(pod).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			deletes.Add(1)
			return cl.Delete(ctx, obj, opts...)
		},
	}).Build()
	p := &PodRestarter{Client: c, Pod: types.NamespacedName{Name: "git-0", Namespace: "default"}, Delay: 20 * time.Millisecond}

	p.Restart("keycloak")
	p.Restart("github")
	time.Sleep(200 * time.Millisecond)

	if n := deletes.Load(); n != 1 {
		t.Fatalf("deleted the pod %d times, want 1", n)
	}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(pod), &corev1.Pod{}); err == nil {
		t.Fatal("pod still exists")
	}

	// A later change restarts again.
	p.Restart("keycloak")
	time.Sleep(200 * time.Millisecond)
	if n := deletes.Load(); n != 2 {
		t.Fatalf("deleted the pod %d times after a second change, want 2", n)
	}
}

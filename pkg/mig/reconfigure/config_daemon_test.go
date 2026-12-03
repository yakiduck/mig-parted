/*
 * Copyright (c) 2026, NVIDIA CORPORATION. All rights reserved.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package reconfigure

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestConfigDaemonLifecycle(t *testing.T) {
	for _, initial := range []string{"true", "false", "paused-for-mig-change", ""} {
		t.Run("label="+initial, func(t *testing.T) {
			node := corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node", Labels: map[string]string{}}}
			if initial != "" {
				node.Labels["synapse.ecns.easystack.io/gpu.deploy.config-daemon"] = initial
			}
			patches := make(chan map[string]string, 8)
			client := newConfigDaemonClient(t, func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if req.Method == http.MethodPatch {
					var patch corev1.Node
					if err := json.NewDecoder(req.Body).Decode(&patch); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					patches <- patch.Labels
				}
				_ = json.NewEncoder(w).Encode(node)
			})
			r := &Reconfigure{ctx: t.Context(), clientset: client, opts: &Options{NodeName: "node"}}
			require.NoError(t, r.getCurrentNodeLabels())

			checkLabel := func(labels map[string]string, paused bool) {
				value, present := labels[configDaemonDeployLabel]
				if initial == "" {
					require.False(t, present, "must not enable a component absent from the node")
					return
				}
				expected := "true"
				if paused {
					expected = "paused-for-mig-change"
				}
				if initial == "false" {
					expected = "false"
				}
				require.Equal(t, expected, value)
			}
			require.NoError(t, r.shutdownKubernetesGPUClients())
			checkLabel(<-patches, true)

			original := NoRestartK8sDaemonsetsOnExit
			t.Cleanup(func() { NoRestartK8sDaemonsetsOnExit = original })
			require.NoError(t, r.restartKubernetesGPUClients())
			checkLabel(<-patches, false)

			// Failure cleanup must restore the component as well.
			NoRestartK8sDaemonsetsOnExit = false
			require.NoError(t, r.setState(migStateFailed))
			checkLabel(<-patches, false)
			require.Equal(t, migStateFailed, (<-patches)[migConfigStateLabel])
		})
	}
}

func TestWaitForConfigDaemonShutdownFailure(t *testing.T) {
	client := newConfigDaemonClient(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Query().Get("labelSelector") == "component=gpu-config-daemon" {
			assert.Equal(t, "/api/v1/namespaces/gpu-clients/pods", req.URL.Path)
			assert.Equal(t, "spec.nodeName=node", req.URL.Query().Get("fieldSelector"))
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden})
			return
		}
		_ = json.NewEncoder(w).Encode(corev1.PodList{Items: []corev1.Pod{}})
	})
	r := &Reconfigure{
		ctx: t.Context(), clientset: client,
		opts: &Options{NodeName: "node", DefaultGPUClientsNamespace: "gpu-clients"},
	}
	require.ErrorContains(t, r.waitForPodsToBeDeleted(), "gpu-config-daemon pod did not shutdown")
}

func TestWaitForConfigDaemonShutdown(t *testing.T) {
	var requests atomic.Int32
	client := newConfigDaemonClient(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		pods := corev1.PodList{Items: []corev1.Pod{}}
		if req.URL.Query().Get("labelSelector") == "component=gpu-config-daemon" && requests.Add(1) == 1 {
			pods.Items = append(pods.Items, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "gpu-config-daemon"}})
		}
		_ = json.NewEncoder(w).Encode(pods)
	})
	r := &Reconfigure{
		ctx: t.Context(), clientset: client,
		opts: &Options{NodeName: "node", DefaultGPUClientsNamespace: "gpu-clients"},
	}
	require.NoError(t, r.waitForPodsToBeDeleted())
	require.EqualValues(t, 2, requests.Load(), "must wait until the config daemon pod is deleted")
}

// Exercise the real client serialization without opening a local socket.
type configDaemonTransport func(*http.Request) (*http.Response, error)

func (f configDaemonTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func newConfigDaemonClient(t *testing.T, handler http.HandlerFunc) *kubernetes.Clientset {
	t.Helper()
	client, err := kubernetes.NewForConfigAndClient(&rest.Config{Host: "https://kubernetes.example"}, &http.Client{
		Transport: configDaemonTransport(func(req *http.Request) (*http.Response, error) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			return response.Result(), nil
		}),
	})
	require.NoError(t, err)
	return client
}

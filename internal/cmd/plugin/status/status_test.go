/*
Copyright © contributors to CloudNativePG, established as
CloudNativePG a Series of LF Projects, LLC.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

SPDX-License-Identifier: Apache-2.0
*/

package status

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/cloudnative-pg/cnpg-i/pkg/identity"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("getPrimaryPromotionTime", func() {
	var cluster *apiv1.Cluster

	Context("when CurrentPrimaryTimestamp is empty", func() {
		BeforeEach(func() {
			cluster = &apiv1.Cluster{
				Status: apiv1.ClusterStatus{
					CurrentPrimaryTimestamp: "",
				},
			}
		})

		It("should return an empty string", func() {
			Expect(getPrimaryPromotionTime(cluster)).To(Equal(""))
		})
	})

	Context("when CurrentPrimaryTimestamp is valid", func() {
		It("should return the formatted timestamp", func() {
			now := time.Now()
			uptime := 1 * time.Hour
			currentPrimaryTimestamp := now.Add(-uptime)

			cluster = &apiv1.Cluster{
				Status: apiv1.ClusterStatus{
					CurrentPrimaryTimestamp: currentPrimaryTimestamp.Format(metav1.RFC3339Micro),
				},
			}

			expected := fmt.Sprintf("%s (%s)", currentPrimaryTimestamp.Round(time.Second), uptime)
			Expect(getPrimaryPromotionTimeIdempotent(cluster, now)).To(Equal(expected))
		})
	})

	Context("when CurrentPrimaryTimestamp is invalid", func() {
		BeforeEach(func() {
			cluster = &apiv1.Cluster{
				Status: apiv1.ClusterStatus{
					CurrentPrimaryTimestamp: "invalid timestamp",
				},
			}
		})

		It("should return the error message", func() {
			Expect(getPrimaryPromotionTime(cluster)).To(ContainSubstring("error"))
		})
	})
})

var _ = Describe("getWalArchivingStatus", func() {
	It("should return 'Disabled' when WAL archiving is disabled", func() {
		result := getWalArchivingStatus(false, "", true)
		Expect(result).To(ContainSubstring("Disabled"))
	})

	It("should return 'OK' when archiving is working", func() {
		result := getWalArchivingStatus(true, "", false)
		Expect(result).To(ContainSubstring("OK"))
	})

	It("should return 'Failing' when there is a failed WAL", func() {
		result := getWalArchivingStatus(false, "000000010000000000000001", false)
		Expect(result).To(ContainSubstring("Failing"))
	})

	It("should return 'OK' even when there is a failed WAL if archiving is working", func() {
		result := getWalArchivingStatus(true, "000000010000000000000001", false)
		Expect(result).To(ContainSubstring("OK"))
	})

	It("should return 'Starting Up' when archiving hasn't started yet", func() {
		result := getWalArchivingStatus(false, "", false)
		Expect(result).To(ContainSubstring("Starting Up"))
	})

	It("should prioritize 'Disabled' over other statuses", func() {
		// Even if archiving is working, disabled should take precedence
		result := getWalArchivingStatus(true, "", true)
		Expect(result).To(ContainSubstring("Disabled"))
	})
})

var _ = Describe("groupInstancesByFailureDomain", func() {
	const (
		zoneLabel   = "topology.kubernetes.io/zone"
		regionLabel = "topology.kubernetes.io/region"
		primary     = "cluster-1"
		replica1    = "cluster-2"
		replica2    = "cluster-3"
	)

	makeCluster := func(
		failureDomainKeys []string,
		instances map[apiv1.PodName]apiv1.PodTopologyLabels,
		extracted bool,
	) *apiv1.Cluster {
		cluster := &apiv1.Cluster{}
		cluster.Status.CurrentPrimary = primary
		names := make([]string, 0, len(instances))
		for name := range instances {
			names = append(names, string(name))
		}
		cluster.Status.InstancesStatus = map[apiv1.PodStatus][]string{apiv1.PodHealthy: names}
		cluster.Status.Topology = apiv1.Topology{
			SuccessfullyExtracted: extracted,
			Instances:             instances,
		}
		if failureDomainKeys != nil {
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				NodeFailureDomainKeys: failureDomainKeys,
			}
		}
		return cluster
	}

	It("returns nil when no failure domain keys are set", func() {
		cluster := makeCluster(nil, map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary: {zoneLabel: "az1"},
		}, true)
		Expect(groupInstancesByFailureDomain(cluster)).To(BeNil())
	})

	It("returns nil when topology extraction failed", func() {
		cluster := makeCluster([]string{zoneLabel}, nil, false)
		Expect(groupInstancesByFailureDomain(cluster)).To(BeNil())
	})

	It("groups instances into two domains with a single key", func() {
		cluster := makeCluster([]string{zoneLabel}, map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: "az2"},
			replica2: {zoneLabel: "az1"},
		}, true)

		groups := groupInstancesByFailureDomain(cluster)
		Expect(groups).To(HaveLen(2))

		// az1 comes first (cluster-1 < cluster-2 in sort order)
		Expect(groups[0].display).To(Equal("az1"))
		Expect(groups[0].instances).To(ConsistOf(primary, replica2))
		Expect(groups[0].hasPrimary).To(BeTrue())

		Expect(groups[1].display).To(Equal("az2"))
		Expect(groups[1].instances).To(ConsistOf(replica1))
		Expect(groups[1].hasPrimary).To(BeFalse())
	})

	It("produces a single group when all instances share the same domain", func() {
		cluster := makeCluster([]string{zoneLabel}, map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: "az1"},
		}, true)

		groups := groupInstancesByFailureDomain(cluster)
		Expect(groups).To(HaveLen(1))
		Expect(groups[0].hasPrimary).To(BeTrue())
	})

	It("marks instances that are not ready", func() {
		cluster := makeCluster([]string{zoneLabel}, map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: "az2"},
		}, true)
		cluster.Status.InstancesStatus = map[apiv1.PodStatus][]string{
			apiv1.PodHealthy: {primary},
			apiv1.PodFailed:  {replica1},
		}

		groups := groupInstancesByFailureDomain(cluster)
		Expect(groups).To(HaveLen(2))
		Expect(groups[1].instances).To(ConsistOf(replica1 + " (not ready)"))
	})

	It("renders an empty label value as <empty>", func() {
		cluster := makeCluster([]string{zoneLabel}, map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: ""},
		}, true)

		groups := groupInstancesByFailureDomain(cluster)
		Expect(groups).To(HaveLen(2))
		Expect(groups[0].display).To(Equal("<empty>"))
		Expect(groups[0].instances).To(ConsistOf(replica1))
		Expect(groups[1].display).To(Equal("az1"))
	})

	It("formats the display value as key=value pairs for multiple keys", func() {
		cluster := makeCluster([]string{zoneLabel, regionLabel}, map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1", regionLabel: "us-east-1"},
			replica1: {zoneLabel: "az2", regionLabel: "us-east-1"},
		}, true)

		groups := groupInstancesByFailureDomain(cluster)
		Expect(groups).To(HaveLen(2))
		Expect(groups[0].display).To(ContainSubstring("topology.kubernetes.io/zone=az1"))
		Expect(groups[0].display).To(ContainSubstring("topology.kubernetes.io/region=us-east-1"))
	})
})

var _ = Describe("status without the pods/exec permission", func() {
	var client *fake.Clientset

	BeforeEach(func() {
		client = fake.NewSimpleClientset()
		client.PrependReactor("create", "selfsubjectaccessreviews",
			func(action k8stesting.Action) (bool, runtime.Object, error) {
				review, ok := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
				Expect(ok).To(BeTrue())
				review.Status.Allowed = false
				return true, review, nil
			})
	})

	It("reports it without running du", func() {
		fullStatus := &PostgresqlStatus{
			PrimaryPod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cluster-example-1"}},
		}

		size, err := fullStatus.getClusterSize(context.Background(), client, time.Second)

		Expect(err).To(MatchError(errExecNotPermitted))
		Expect(size).To(BeEmpty())

		actions := client.Actions()
		Expect(actions).To(HaveLen(1))
		review, ok := actions[0].(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		Expect(ok).To(BeTrue())
		Expect(review.Spec.ResourceAttributes).To(Equal(&authorizationv1.ResourceAttributes{
			Namespace:   "default",
			Verb:        "create",
			Resource:    "pods",
			Subresource: "exec",
			Name:        "cluster-example-1",
		}))
	})

	It("skips the configuration reads", func() {
		fullStatus := &PostgresqlStatus{
			PrimaryPod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cluster-example-1"}},
		}

		errs := fullStatus.printPostgresConfiguration(context.Background(), client, time.Second)

		Expect(errs).To(BeEmpty())
		Expect(client.Actions()).To(HaveLen(1))
	})

	It("does not blame the permission when there is no primary Pod", func() {
		fullStatus := &PostgresqlStatus{}

		_, err := fullStatus.getClusterSize(context.Background(), client, time.Second)

		Expect(err).To(MatchError(utils.ErrorContainerNotFound))
		Expect(client.Actions()).To(BeEmpty())
	})
})

// capturePluginStatus returns what printPluginStatus writes to stdout for a
// plugin reporting the given capabilities.
func capturePluginStatus(capabilities ...string) string {
	GinkgoHelper()

	fullStatus := &PostgresqlStatus{
		Cluster: &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				PluginStatus: []apiv1.PluginStatus{
					{
						Name:         "barman-cloud.cloudnative-pg.io",
						Version:      "0.16.0",
						Capabilities: capabilities,
					},
				},
			},
		},
	}

	old := os.Stdout
	r, w, err := os.Pipe()
	Expect(err).ToNot(HaveOccurred())
	os.Stdout = w
	defer func() { os.Stdout = old }()

	fullStatus.printPluginStatus(0)

	Expect(w.Close()).To(Succeed())
	output, err := io.ReadAll(r)
	Expect(err).ToNot(HaveOccurred())
	return string(output)
}

var _ = Describe("printPluginStatus", func() {
	// Fails when a cnpg-i bump adds a capability without a label.
	It("never prints the raw name of a known capability", func() {
		for value, name := range identity.PluginCapability_Service_Type_name {
			if value == int32(identity.PluginCapability_Service_TYPE_UNSPECIFIED) {
				continue
			}
			Expect(capturePluginStatus(name)).ToNot(ContainSubstring(name),
				"capability %s has no label in printPluginStatus", name)
		}
	})
})

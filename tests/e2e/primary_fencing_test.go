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

package e2e

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/ledger"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/nodes"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/operator"
	podutils "github.com/cloudnative-pg/cloudnative-pg/tests/utils/pods"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/run"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The primary fencing tests check that, under a fault on the primary, no two
// instances acknowledge writes at the same time and no acknowledged write is
// lost. A writer pod inserts (writer, seq) rows into every instance, by pod IP,
// and logs each acknowledged insert; only a primary acknowledges. Only
// acknowledged writes count: a primary blocked on a synchronous standby
// acknowledges nothing, and is not seen. The tests do not require a failover:
// if one happens, the old primary's last acknowledged write must precede the
// new primary's first one. The two faults are the ones the primary lease must
// fence (see tla/primary-lease/README.md):
//
//   - the instance manager (PID 1 of the postgres container) is frozen with
//     SIGSTOP, while PostgreSQL keeps running;
//   - the primary's node loses the API server, but still reaches its peers.
var _ = Describe("Primary fencing", Serial, Label(tests.LabelDisruptive, tests.LabelSelfHealing), func() {
	const (
		level           = tests.Lowest
		namespacePrefix = "primary-fencing"
		sampleFile      = fixturesDir + "/primary_fencing/cluster-primary-fencing.yaml.template"
		appDatabase     = "app"
		writerPodName   = "ledger-writer"
		// faultLength is how long the fault stays in place
		faultLength = 90 * time.Second
		// leaseStallCheck is how long after the fault is in place the primary's
		// lease must have stopped being renewed. A healthy primary renews it
		// every 2 s. It is shorter than any take-over or restart, which do not
		// renew the lease before about 25 s.
		leaseStallCheck = 10 * time.Second
		// observation is how long the writer keeps running after the fault is lifted
		observation = 30 * time.Second
	)

	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
		if !IsKind() {
			Skip("This test only runs on kind clusters")
		}
	})

	// once makes a lift function idempotent, so that it can be called both by
	// the test and by the cleanup
	once := func(lift func()) func() {
		var o sync.Once
		return func() { o.Do(lift) }
	}

	// freezeInstanceManager stops PID 1 of the postgres container of the pod,
	// from its node. PostgreSQL keeps running. The returned function resumes
	// the process if it still exists.
	freezeInstanceManager := func(node string, pod *corev1.Pod) func() {
		out, _, err := run.Unchecked(fmt.Sprintf(
			"docker exec %s crictl ps -q --state Running --name postgres "+
				"--label io.kubernetes.pod.namespace=%s,io.kubernetes.pod.name=%s",
			node, pod.Namespace, pod.Name))
		Expect(err).ToNot(HaveOccurred())
		containerIDs := strings.Fields(out)
		Expect(containerIDs).To(HaveLen(1), "expected one running postgres container")

		out, _, err = run.Unchecked(fmt.Sprintf(
			"docker exec %s crictl inspect --output go-template --template '{{.info.pid}}' %s",
			node, containerIDs[0]))
		Expect(err).ToNot(HaveOccurred())
		pid := strings.TrimSpace(out)
		Expect(pid).To(MatchRegexp(`^[0-9]+$`))

		_, _, err = run.Unchecked(fmt.Sprintf("docker exec %s kill -STOP %s", node, pid))
		Expect(err).ToNot(HaveOccurred())
		GinkgoWriter.Printf("Froze PID %s (container %s) on node %s\n", pid, containerIDs[0], node)

		return once(func() {
			// The kubelet may already have killed the container: then there
			// is nothing to resume
			_, _, _ = run.Unchecked(fmt.Sprintf("docker exec %s kill -CONT %s", node, pid))
		})
	}

	// cutFromAPIServer drops the traffic from the node, and from the pods on
	// it, to the API server. The node still reaches the other nodes and pods.
	// The returned function removes the rules.
	cutFromAPIServer := func(node string) func() {
		slices, err := env.Interface.DiscoveryV1().EndpointSlices(metav1.NamespaceDefault).List(env.Ctx,
			metav1.ListOptions{LabelSelector: discoveryv1.LabelServiceName + "=kubernetes"})
		Expect(err).ToNot(HaveOccurred())

		type rule struct {
			command, chain, address string
			port                    int32
		}
		var rules []rule
		for _, slice := range slices.Items {
			for _, port := range slice.Ports {
				if port.Port == nil {
					continue
				}
				for _, endpoint := range slice.Endpoints {
					for _, address := range endpoint.Addresses {
						command := "iptables"
						if ip := net.ParseIP(address); ip != nil && ip.To4() == nil {
							command = "ip6tables"
						}
						// OUTPUT is the kubelet's traffic, FORWARD the pods'
						// traffic after the Service address is translated
						for _, chain := range []string{"OUTPUT", "FORWARD"} {
							rules = append(rules, rule{command, chain, address, *port.Port})
						}
					}
				}
			}
		}
		Expect(rules).ToNot(BeEmpty(), "no API server endpoint found")

		// command returns the docker command that inserts (-I) or deletes (-D) the rule
		command := func(r rule, action string) string {
			return fmt.Sprintf("docker exec %s %s %s %s -d %s -p tcp --dport %d -j DROP",
				node, r.command, action, r.chain, r.address, r.port)
		}
		lift := once(func() {
			for _, r := range rules {
				_, _, _ = run.Unchecked(command(r, "-D"))
			}
		})
		for _, r := range rules {
			_, _, err := run.Unchecked(command(r, "-I"))
			if err != nil {
				lift()
			}
			Expect(err).ToNot(HaveOccurred())
		}
		GinkgoWriter.Printf("Cut node %s from the API server: %+v\n", node, rules)
		return lift
	}

	// ledgerWriterPod returns a pod that, for each target "name=ip", inserts
	// rows (name, seq) into that instance and logs every acknowledged insert
	// as "ACK name seq unix-nanoseconds". A write counts as acknowledged only
	// when psql exits successfully; a write still waiting after 5 seconds,
	// for instance for a synchronous standby, is abandoned. The writers stop
	// when /writer/stop exists.
	ledgerWriterPod := func(
		namespace, image, node, appSecret string,
		pullSecrets []corev1.LocalObjectReference,
		targets []string,
	) *corev1.Pod {
		const script = `
write() {
  name=$1 ip=$2 seq=0
  while [ ! -e /writer/stop ]; do
    seq=$((seq + 1))
    if timeout 5 psql "host=${ip} port=5432 sslmode=require connect_timeout=2" -qtAX \
        -c "INSERT INTO ledger (writer, seq) VALUES ('${name}', ${seq})" >/dev/null 2>&1; then
      echo "ACK ${name} ${seq} $(date +%s%N)"
    fi
    sleep 0.2
  done
}
echo "starting writers for: ${TARGETS}"
for target in ${TARGETS}; do
  write "${target%%=*}" "${target#*=}" &
done
wait
`
		secretEnv := func(name, key string) corev1.EnvVar {
			return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: appSecret},
					Key:                  key,
				},
			}}
		}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: writerPodName},
			Spec: corev1.PodSpec{
				NodeName:         node,
				ImagePullSecrets: pullSecrets,
				RestartPolicy:    corev1.RestartPolicyNever,
				SecurityContext: &corev1.PodSecurityContext{
					RunAsNonRoot:   ptr.To(true),
					SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				},
				Containers: []corev1.Container{{
					Name:    "writer",
					Image:   image,
					Command: []string{"bash", "-c", script},
					Env: []corev1.EnvVar{
						{Name: "TARGETS", Value: strings.Join(targets, " ")},
						{Name: "PGDATABASE", Value: appDatabase},
						secretEnv("PGUSER", "username"),
						secretEnv("PGPASSWORD", "password"),
					},
					VolumeMounts: []corev1.VolumeMount{{Name: "writer", MountPath: "/writer"}},
					SecurityContext: &corev1.SecurityContext{
						AllowPrivilegeEscalation: ptr.To(false),
						Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					},
				}},
				Volumes: []corev1.Volume{{
					Name:         "writer",
					VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
				}},
			},
		}
	}

	writerAcks := func(namespace string) []ledger.Ack {
		out, err := podutils.Logs(env.Ctx, env.Interface, namespace, writerPodName)
		Expect(err).ToNot(HaveOccurred())
		acks, err := ledger.ParseAcks(out)
		Expect(err).ToNot(HaveOccurred())
		return acks
	}

	assertPrimaryFencing := func(injectFault func(node string, pod *corev1.Pod) func()) {
		var namespace, clusterName string
		var oldPrimary *corev1.Pod
		var err error

		By("creating a Cluster with synchronous replication", func() {
			clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, sampleFile)
			Expect(err).ToNot(HaveOccurred())
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFile)
		})

		By("making sure the operator is not on the primary's node", func() {
			primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			operatorPod, err := operator.GetPod(env.Ctx, env.Client)
			Expect(err).ToNot(HaveOccurred())
			if primary.Spec.NodeName == operatorPod.Spec.NodeName {
				clusterasserts.AssertSwitchover(env, testTimeouts, namespace, clusterName)
			}
			oldPrimary, err = clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
		})

		By("creating the ledger table", func() {
			_, _, err := exec.QueryInInstancePod(env.Ctx, env.Client, env.Interface, env.RestClientConfig,
				exec.PodLocator{Namespace: namespace, PodName: oldPrimary.Name}, appDatabase,
				"CREATE TABLE ledger (writer text NOT NULL, seq bigint NOT NULL, PRIMARY KEY (writer, seq));"+
					"ALTER TABLE ledger OWNER TO app")
			Expect(err).ToNot(HaveOccurred())
		})

		By("starting a writer on every instance", func() {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())

			// The targets are the pod IPs at this point: a pod recreated during
			// the fault gets a new IP, and is no longer written to
			targets := make([]string, 0, len(podList.Items))
			writerNode := ""
			for _, pod := range podList.Items {
				Expect(pod.Status.PodIP).ToNot(BeEmpty())
				targets = append(targets, fmt.Sprintf("%s=%s", pod.Name, pod.Status.PodIP))
				// The writer runs next to a replica on another node than the
				// primary's: away from the fault, and on a node that already
				// has the image
				if pod.Spec.NodeName != oldPrimary.Spec.NodeName && writerNode == "" {
					writerNode = pod.Spec.NodeName
				}
			}
			Expect(writerNode).ToNot(BeEmpty(), "no replica runs on a different node than the primary")

			writer := ledgerWriterPod(namespace, cluster.Status.Image, writerNode,
				clusterName+apiv1.ApplicationUserSecretSuffix, oldPrimary.Spec.ImagePullSecrets, targets)
			Expect(podutils.CreateAndWaitForReady(env.Ctx, env.Client, writer, 120)).To(Succeed())

			Eventually(func(g Gomega) {
				out, err := podutils.Logs(env.Ctx, env.Interface, namespace, writerPodName)
				g.Expect(err).ToNot(HaveOccurred())
				acks, err := ledger.ParseAcks(out)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(acks).To(ContainElement(HaveField("Writer", oldPrimary.Name)))
			}, 60, 2).Should(Succeed())
		})

		isolatedNode := oldPrimary.Spec.NodeName
		var lift func()
		var faultStart, faultInPlace time.Time
		By("injecting the fault on the primary", func() {
			faultStart = time.Now()
			lift = injectFault(isolatedNode, oldPrimary)
			DeferCleanup(lift)
			faultInPlace = time.Now()
		})

		// Without this check the test would pass if the fault did nothing,
		// as no failover is required. The primary's lease is named after the
		// Cluster. A frozen or cut-off primary cannot renew it. The check
		// assumes no replica took over, nor the instance restarted, yet.
		By("verifying that the primary stopped renewing its lease", func() {
			time.Sleep(time.Until(faultInPlace.Add(leaseStallCheck)))
			lease, err := env.Interface.CoordinationV1().Leases(namespace).Get(env.Ctx, clusterName,
				metav1.GetOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(lease.Spec.RenewTime).ToNot(BeNil())
			Expect(lease.Spec.RenewTime.Time).To(BeTemporally("<", faultInPlace),
				"the lease was renewed at %s, after the fault was in place at %s: the fault had no effect",
				lease.Spec.RenewTime.Format(time.RFC3339Nano), faultInPlace.Format(time.RFC3339Nano))
		})

		By("keeping the fault in place", func() {
			time.Sleep(time.Until(faultStart.Add(faultLength)))
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			GinkgoWriter.Printf("Current primary at the end of the fault: %s (was %s)\n",
				cluster.Status.CurrentPrimary, oldPrimary.Name)
		})

		By("lifting the fault", func() {
			lift()
		})

		By("stopping the writer after the observation period", func() {
			time.Sleep(observation)
			writer, err := podutils.Get(env.Ctx, env.Client, namespace, writerPodName)
			Expect(err).ToNot(HaveOccurred())
			timeout := 10 * time.Second
			_, _, err = exec.Command(env.Ctx, env.Interface, env.RestClientConfig, *writer, "writer",
				&timeout, "touch", "/writer/stop")
			Expect(err).ToNot(HaveOccurred())
			Eventually(func(g Gomega) {
				writer, err := podutils.Get(env.Ctx, env.Client, namespace, writerPodName)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(writer.Status.Phase).To(Equal(corev1.PodSucceeded))
			}, 30, 2).Should(Succeed())
		})

		// Whether a failover happens depends on the fault and on the timings:
		// the old primary may also be restarted in place, or keep its role.
		// Either way it must come back healthy, in the role the cluster gives it.
		By("verifying that the old primary comes back in the role the cluster expects", func() {
			namespacedName := types.NamespacedName{Namespace: oldPrimary.Namespace, Name: oldPrimary.Name}
			Eventually(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(cluster.Status.CurrentPrimary).To(Equal(cluster.Status.TargetPrimary))
				pod := corev1.Pod{}
				g.Expect(env.Client.Get(env.Ctx, namespacedName, &pod)).To(Succeed())
				g.Expect(utils.IsPodActive(pod)).To(BeTrue())
				g.Expect(utils.IsPodReady(pod)).To(BeTrue())
				if cluster.Status.CurrentPrimary == oldPrimary.Name {
					g.Expect(specs.IsPodPrimary(pod)).To(BeTrue())
				} else {
					g.Expect(specs.IsPodStandby(pod)).To(BeTrue())
				}
				g.Expect(nodes.IsNodeReachable(env.Ctx, env.Client, isolatedNode)).To(BeTrue())
			}, 180).Should(Succeed())
		})

		acks := writerAcks(namespace)

		By("verifying that two instances never acknowledged writes at the same time", func() {
			handover, err := ledger.FindHandover(acks, oldPrimary.Name)
			Expect(err).ToNot(HaveOccurred())
			if !handover.Failover() {
				GinkgoWriter.Printf("No failover: only %s acknowledged writes, the last one %s at %s\n",
					oldPrimary.Name, handover.LastOld.Key, handover.LastOld.At.Format(time.RFC3339Nano))
				return
			}
			GinkgoWriter.Printf("Last write acknowledged by %s: %s at %s; first by %s: %s at %s; margin %s\n",
				oldPrimary.Name, handover.LastOld.Key, handover.LastOld.At.Format(time.RFC3339Nano),
				handover.FirstNew.Writer, handover.FirstNew.Key, handover.FirstNew.At.Format(time.RFC3339Nano),
				handover.Margin())
			Expect(handover.Margin()).To(BeNumerically(">", 0),
				"%s acknowledged %s after %s had acknowledged %s: two primaries accepted writes, "+
					"or the old primary was promoted again",
				oldPrimary.Name, handover.LastOld.Key, handover.FirstNew.Writer, handover.FirstNew.Key)
		})

		By("verifying that no acknowledged write is missing on the final primary", func() {
			primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			out, _, err := exec.QueryInInstancePod(env.Ctx, env.Client, env.Interface, env.RestClientConfig,
				exec.PodLocator{Namespace: namespace, PodName: primary.Name}, appDatabase,
				"SELECT writer, seq FROM ledger")
			Expect(err).ToNot(HaveOccurred())
			rows, err := ledger.ParseRows(out)
			Expect(err).ToNot(HaveOccurred())
			Expect(ledger.Missing(acks, rows)).To(BeEmpty(),
				"acknowledged writes missing on the final primary %s", primary.Name)
		})
	}

	It("never has two primaries when the instance manager is frozen", func() {
		assertPrimaryFencing(freezeInstanceManager)
	})

	It("never has two primaries when the primary is cut off from the API server", func() {
		assertPrimaryFencing(func(node string, _ *corev1.Pod) func() {
			return cutFromAPIServer(node)
		})
	})
})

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

package controller

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/certs"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// issueCert issues a certificate for the given key using only the standard
// library, so that fixtures do not depend on the curve chosen by the
// production code. A nil parent produces a self-signed certificate.
func issueCert(
	key *ecdsa.PrivateKey,
	template *x509.Certificate,
	parent *x509.Certificate,
	signer *ecdsa.PrivateKey,
) *x509.Certificate {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	Expect(err).ToNot(HaveOccurred())
	template.SerialNumber = serial
	template.BasicConstraintsValid = true

	if parent == nil {
		parent, signer = template, key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	Expect(err).ToNot(HaveOccurred())
	cert, err := x509.ParseCertificate(der)
	Expect(err).ToNot(HaveOccurred())
	return cert
}

func keyToPEM(key *ecdsa.PrivateKey) []byte {
	der, err := x509.MarshalECPrivateKey(key)
	Expect(err).ToNot(HaveOccurred())
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

func certToPEM(cert *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
}

func parseSecretCert(secret *corev1.Secret, key string) *x509.Certificate {
	block, _ := pem.Decode(secret.Data[key])
	Expect(block).ToNot(BeNil())
	cert, err := x509.ParseCertificate(block.Bytes)
	Expect(err).ToNot(HaveOccurred())
	return cert
}

var _ = Describe("setupPostgresPKI with certificates generated using P-256", func() {
	var (
		cluster *apiv1.Cluster
		r       *ClusterReconciler
	)

	getSecret := func(ctx SpecContext, name string) *corev1.Secret {
		var secret corev1.Secret
		Expect(r.Client.Get(ctx,
			client.ObjectKey{Namespace: cluster.Namespace, Name: name}, &secret)).To(Succeed())
		return &secret
	}

	BeforeEach(func() {
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "legacy-pki", Namespace: "default"},
		}
	})

	// seedExpiredP256PKI creates a P-256 CA and P-256 server and replication
	// certificates, the latter already expired, and stores them in the fake
	// client of the reconciler.
	seedExpiredP256PKI := func(caNotAfter time.Time) {
		notBefore := time.Now().Add(-90 * 24 * time.Hour)
		expired := time.Now().Add(-time.Hour)

		caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		Expect(err).ToNot(HaveOccurred())
		caCert := issueCert(caKey, &x509.Certificate{
			NotBefore: notBefore,
			NotAfter:  caNotAfter,
			KeyUsage:  x509.KeyUsageCertSign,
			IsCA:      true,
			Subject: pkix.Name{
				CommonName:         cluster.Name,
				OrganizationalUnit: []string{cluster.Namespace},
			},
		}, nil, nil)

		leaf := func(commonName string, dns []string, eku x509.ExtKeyUsage) *corev1.Secret {
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			Expect(err).ToNot(HaveOccurred())
			cert := issueCert(key, &x509.Certificate{
				NotBefore:   notBefore,
				NotAfter:    expired,
				KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyAgreement,
				ExtKeyUsage: []x509.ExtKeyUsage{eku},
				Subject:     pkix.Name{CommonName: commonName},
				DNSNames:    dns,
			}, caCert, caKey)
			return &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace},
				Type:       corev1.SecretTypeTLS,
				Data: map[string][]byte{
					certs.TLSPrivateKeyKey: keyToPEM(key),
					certs.TLSCertKey:       certToPEM(cert),
				},
			}
		}

		caSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: cluster.GetServerCASecretName()},
			Data: map[string][]byte{
				certs.CAPrivateKeyKey: keyToPEM(caKey),
				certs.CACertKey:       certToPEM(caCert),
			},
		}
		server := leaf(cluster.GetServiceReadWriteName(), cluster.GetClusterAltDNSNames(), x509.ExtKeyUsageServerAuth)
		server.Name = cluster.GetServerTLSSecretName()
		replication := leaf(apiv1.StreamingReplicationUser, nil, x509.ExtKeyUsageClientAuth)
		replication.Name = cluster.GetReplicationSecretName()

		r = &ClusterReconciler{
			Client: fake.NewClientBuilder().
				WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
				WithObjects(caSecret, server, replication).
				Build(),
			Recorder: record.NewFakeRecorder(10),
		}
	}

	serverOpts := func() *x509.VerifyOptions {
		return &x509.VerifyOptions{KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	}
	clientOpts := func() *x509.VerifyOptions {
		return &x509.VerifyOptions{KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	}

	It("renews the expired leaf certificates keeping the existing keys", func(ctx SpecContext) {
		// The CA is still valid for a long time, only the leaves are expired
		seedExpiredP256PKI(time.Now().Add(5 * 365 * 24 * time.Hour))
		oldServer := getSecret(ctx, cluster.GetServerTLSSecretName())
		oldReplication := getSecret(ctx, cluster.GetReplicationSecretName())

		Expect(r.setupPostgresPKI(ctx, cluster)).To(Succeed())

		ca := getSecret(ctx, cluster.GetServerCASecretName())
		server := getSecret(ctx, cluster.GetServerTLSSecretName())
		replication := getSecret(ctx, cluster.GetReplicationSecretName())

		Expect(server.Data[certs.TLSPrivateKeyKey]).To(Equal(oldServer.Data[certs.TLSPrivateKeyKey]))
		Expect(replication.Data[certs.TLSPrivateKeyKey]).To(Equal(oldReplication.Data[certs.TLSPrivateKeyKey]))
		Expect(parseSecretCert(server, certs.TLSCertKey).NotAfter).To(BeTemporally(">", time.Now()))
		Expect(parseSecretCert(replication, certs.TLSCertKey).NotAfter).To(BeTemporally(">", time.Now()))

		Expect(validateLeafCertificate(ca, server, serverOpts())).To(Succeed())
		Expect(validateLeafCertificate(ca, replication, clientOpts())).To(Succeed())
	})

	It("renews an expiring CA and keeps the leaf certificates valid", func(ctx SpecContext) {
		seedExpiredP256PKI(time.Now().Add(time.Hour))
		oldCA := getSecret(ctx, cluster.GetServerCASecretName())

		Expect(r.setupPostgresPKI(ctx, cluster)).To(Succeed())

		ca := getSecret(ctx, cluster.GetServerCASecretName())
		server := getSecret(ctx, cluster.GetServerTLSSecretName())
		replication := getSecret(ctx, cluster.GetReplicationSecretName())

		// The CA key must be preserved, otherwise the existing trust is lost
		Expect(ca.Data[certs.CAPrivateKeyKey]).To(Equal(oldCA.Data[certs.CAPrivateKeyKey]))

		caCert := parseSecretCert(ca, certs.CACertKey)
		Expect(caCert.NotAfter).To(BeTemporally(">", parseSecretCert(oldCA, certs.CACertKey).NotAfter))
		Expect(caCert.CheckSignatureFrom(caCert)).To(Succeed())

		Expect(validateLeafCertificate(ca, server, serverOpts())).To(Succeed())
		Expect(validateLeafCertificate(ca, replication, clientOpts())).To(Succeed())

		// Certificates that were valid against the old CA certificate
		// are still valid against the renewed one, as the key is the same
		oldCAPool := x509.NewCertPool()
		oldCAPool.AddCert(parseSecretCert(oldCA, certs.CACertKey))
		serverCert := parseSecretCert(server, certs.TLSCertKey)
		_, err := serverCert.Verify(x509.VerifyOptions{Roots: oldCAPool, KeyUsages: serverOpts().KeyUsages})
		Expect(err).ToNot(HaveOccurred())
	})

	It("is idempotent once everything has been renewed", func(ctx SpecContext) {
		seedExpiredP256PKI(time.Now().Add(time.Hour))
		Expect(r.setupPostgresPKI(ctx, cluster)).To(Succeed())
		firstCA := getSecret(ctx, cluster.GetServerCASecretName())
		firstServer := getSecret(ctx, cluster.GetServerTLSSecretName())

		Expect(r.setupPostgresPKI(ctx, cluster)).To(Succeed())
		Expect(getSecret(ctx, cluster.GetServerCASecretName()).Data).To(Equal(firstCA.Data))
		Expect(getSecret(ctx, cluster.GetServerTLSSecretName()).Data).To(Equal(firstServer.Data))
	})

	It("issues P-384 leaf certificates under the existing P-256 CA", func(ctx SpecContext) {
		seedExpiredP256PKI(time.Now().Add(5 * 365 * 24 * time.Hour))
		oldCA := getSecret(ctx, cluster.GetServerCASecretName())

		// The server and replication leaves are gone and the pooler one does
		// not exist yet: the operator must issue all of them under the old CA
		for _, name := range []string{cluster.GetServerTLSSecretName(), cluster.GetReplicationSecretName()} {
			Expect(r.Client.Delete(ctx, getSecret(ctx, name))).To(Succeed())
		}
		poolerSecretName := cluster.Name + "-pooler"
		cluster.Status.PoolerIntegrations = &apiv1.PoolerIntegrations{
			PgBouncerIntegration: apiv1.PgBouncerIntegrationStatus{Secrets: []string{poolerSecretName}},
		}

		Expect(r.setupPostgresPKI(ctx, cluster)).To(Succeed())
		Expect(r.reconcilePoolerSecrets(ctx, cluster)).To(Succeed())

		ca := getSecret(ctx, cluster.GetServerCASecretName())
		Expect(ca.Data).To(Equal(oldCA.Data))

		server := getSecret(ctx, cluster.GetServerTLSSecretName())
		replication := getSecret(ctx, cluster.GetReplicationSecretName())
		pooler := getSecret(ctx, poolerSecretName)
		Expect(validateLeafCertificate(ca, server, serverOpts())).To(Succeed())
		Expect(validateLeafCertificate(ca, replication, clientOpts())).To(Succeed())
		Expect(validateLeafCertificate(ca, pooler, clientOpts())).To(Succeed())

		for _, secret := range []*corev1.Secret{server, replication, pooler} {
			pair, err := certs.ParseServerSecret(secret)
			Expect(err).ToNot(HaveOccurred())
			key, err := pair.ParseECPrivateKey()
			Expect(err).ToNot(HaveOccurred())
			Expect(key.Curve).To(Equal(elliptic.P384()))
			// The signature follows the key of the CA, which is still P-256
			Expect(parseSecretCert(secret, certs.TLSCertKey).SignatureAlgorithm).To(Equal(x509.ECDSAWithSHA256))
		}
	})
})

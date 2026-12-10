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

package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"time"

	corev1 "k8s.io/api/core/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// These tests make sure that key material generated before the default
// curve moved from P-256 to P-384 keeps working, and that every
// combination of leaf and CA curve can be renewed and verified.

// keyPairOnCurve builds a KeyPair on the given curve using only the standard
// library, so that the fixtures do not depend on the curve chosen by the
// production code. A nil parent produces a self-signed CA.
func keyPairOnCurve(
	curve elliptic.Curve,
	isCA bool,
	commonName string,
	dnsNames []string,
	parent *KeyPair,
) *KeyPair {
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	Expect(err).ToNot(HaveOccurred())

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	Expect(err).ToNot(HaveOccurred())

	template := x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  isCA,
		Subject:               pkix.Name{CommonName: commonName},
		DNSNames:              dnsNames,
	}
	if isCA {
		template.KeyUsage = x509.KeyUsageCertSign
	} else {
		template.KeyUsage = x509.KeyUsageDigitalSignature | x509.KeyUsageKeyAgreement
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}

	var (
		parentCert *x509.Certificate
		signer     = key
	)
	if parent == nil {
		parentCert = &template
	} else {
		parentCert, err = parent.ParseCertificate()
		Expect(err).ToNot(HaveOccurred())
		signer, err = parent.ParseECPrivateKey()
		Expect(err).ToNot(HaveOccurred())
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, parentCert, &key.PublicKey, signer)
	Expect(err).ToNot(HaveOccurred())

	keyDER, err := x509.MarshalECPrivateKey(key)
	Expect(err).ToNot(HaveOccurred())

	return &KeyPair{Private: encodePrivateKey(keyDER), Certificate: encodeCertificate(der)}
}

func expectedSignatureAlgorithm(curve elliptic.Curve) x509.SignatureAlgorithm {
	if curve == elliptic.P384() {
		return x509.ECDSAWithSHA384
	}
	return x509.ECDSAWithSHA256
}

var _ = Describe("Curve compatibility", func() {
	// A slice, not a map, to get the same spec order on every run
	curves := []struct {
		name  string
		curve elliptic.Curve
	}{{"P-256", elliptic.P256()}, {"P-384", elliptic.P384()}}

	for _, leaf := range curves {
		for _, ca := range curves {
			leafName, leafCurve, caName, caCurve := leaf.name, leaf.curve, ca.name, ca.curve
			Context("with a "+leafName+" leaf and a "+caName+" CA", func() {
				var (
					ca   *KeyPair
					leaf *KeyPair
				)
				names := []string{"cluster-rw", "cluster-rw.default.svc"}

				BeforeEach(func() {
					ca = keyPairOnCurve(caCurve, true, "ca", nil, nil)
					leaf = keyPairOnCurve(leafCurve, false, "cluster-rw", names, ca)
				})

				It("renews the leaf keeping its key and a valid chain", func() {
					oldCert, err := leaf.ParseCertificate()
					Expect(err).ToNot(HaveOccurred())
					oldKey := leaf.Private

					caKey, err := ca.ParseECPrivateKey()
					Expect(err).ToNot(HaveOccurred())
					caCert, err := ca.ParseCertificate()
					Expect(err).ToNot(HaveOccurred())

					Expect(leaf.RenewCertificate(caKey, caCert, names)).To(Succeed())

					newCert, err := leaf.ParseCertificate()
					Expect(err).ToNot(HaveOccurred())
					Expect(leaf.Private).To(Equal(oldKey))
					Expect(newCert.SerialNumber).ToNot(Equal(oldCert.SerialNumber))
					Expect(newCert.NotAfter).To(BeTemporally(">", oldCert.NotAfter))
					Expect(newCert.DNSNames).To(ConsistOf(names))
					Expect(newCert.SignatureAlgorithm).To(Equal(expectedSignatureAlgorithm(caCurve)))
					Expect(leaf.IsValid(ca, nil)).To(Succeed())
				})
			})
		}
	}

	// The signature of a leaf is verified against a CA of another curve, and
	// with another hash, when the CA of an existing cluster is replaced.
	for _, oldCA := range curves {
		for _, newCA := range curves {
			oldCAName, oldCACurve, newCAName, newCACurve := oldCA.name, oldCA.curve, newCA.name, newCA.curve
			Context("with a leaf of a "+oldCAName+" CA and a "+newCAName+" CA in the secret", func() {
				const namespace = "default"
				names := []string{"cluster-rw", "cluster-rw.default.svc"}

				var (
					oldCAPair *KeyPair
					secret    *corev1.Secret
				)

				BeforeEach(func() {
					oldCAPair = keyPairOnCurve(oldCACurve, true, "ca", nil, nil)
					leaf := keyPairOnCurve(oldCACurve, false, "cluster-rw", names, oldCAPair)

					// The leaf of the fixture is about to expire, renew it to
					// have the signature as the only reason left to renew
					caKey, err := oldCAPair.ParseECPrivateKey()
					Expect(err).ToNot(HaveOccurred())
					caCert, err := oldCAPair.ParseCertificate()
					Expect(err).ToNot(HaveOccurred())
					Expect(leaf.RenewCertificate(caKey, caCert, names)).To(Succeed())

					secret = leaf.GenerateCertificateSecret(namespace, "leaf")
				})

				It("does not renew the leaf while the CA in the secret signed it", func() {
					renewed, err := RenewLeafCertificate(
						oldCAPair.GenerateCASecret(namespace, "ca"), secret, names)
					Expect(err).ToNot(HaveOccurred())
					Expect(renewed).To(BeFalse())
				})

				It("renews the leaf once when the CA in the secret is another one", func() {
					newCAPair := keyPairOnCurve(newCACurve, true, "ca", nil, nil)
					newCASecret := newCAPair.GenerateCASecret(namespace, "ca")
					oldKey := secret.Data[TLSPrivateKeyKey]

					renewed, err := RenewLeafCertificate(newCASecret, secret, names)
					Expect(err).ToNot(HaveOccurred())
					Expect(renewed).To(BeTrue())
					Expect(secret.Data[TLSPrivateKeyKey]).To(Equal(oldKey))

					pair, err := ParseServerSecret(secret)
					Expect(err).ToNot(HaveOccurred())
					Expect(pair.IsValid(newCAPair, nil)).To(Succeed())

					renewed, err = RenewLeafCertificate(newCASecret, secret, names)
					Expect(err).ToNot(HaveOccurred())
					Expect(renewed).To(BeFalse())
				})
			})
		}
	}

	for _, ca := range curves {
		caName, caCurve := ca.name, ca.curve
		Context("with a "+caName+" CA", func() {
			var ca *KeyPair

			BeforeEach(func() {
				ca = keyPairOnCurve(caCurve, true, "ca", nil, nil)
			})

			It("issues new leaf certificates with the default curve", func() {
				leaf, err := ca.CreateAndSignPair("cluster-rw", CertTypeServer, []string{"cluster-rw"})
				Expect(err).ToNot(HaveOccurred())
				Expect(leaf.IsValid(ca, nil)).To(Succeed())

				key, err := leaf.ParseECPrivateKey()
				Expect(err).ToNot(HaveOccurred())
				Expect(key.Curve).To(Equal(elliptic.P384()))

				cert, err := leaf.ParseCertificate()
				Expect(err).ToNot(HaveOccurred())
				Expect(cert.SignatureAlgorithm).To(Equal(expectedSignatureAlgorithm(caCurve)))
			})

			It("derives a new CA that signs valid leaf certificates", func() {
				derived, err := ca.CreateDerivedCA("derived", "ns")
				Expect(err).ToNot(HaveOccurred())

				derivedCert, err := derived.ParseCertificate()
				Expect(err).ToNot(HaveOccurred())
				caCert, err := ca.ParseCertificate()
				Expect(err).ToNot(HaveOccurred())
				Expect(derivedCert.CheckSignatureFrom(caCert)).To(Succeed())

				leaf, err := derived.CreateAndSignPair("cluster-rw", CertTypeServer, nil)
				Expect(err).ToNot(HaveOccurred())
				Expect(leaf.IsValid(derived, nil)).To(Succeed())
			})
		})
	}

	It("generates the root CA with the default curve", func() {
		ca, err := CreateRootCA("ca", "ns")
		Expect(err).ToNot(HaveOccurred())

		key, err := ca.ParseECPrivateKey()
		Expect(err).ToNot(HaveOccurred())
		Expect(key.Curve).To(Equal(elliptic.P384()))

		cert, err := ca.ParseCertificate()
		Expect(err).ToNot(HaveOccurred())
		Expect(cert.SignatureAlgorithm).To(Equal(x509.ECDSAWithSHA384))
	})

	It("signs a renewed leaf with the hash of the CA that renews it", func() {
		names := []string{"cluster-rw"}
		oldCA := keyPairOnCurve(elliptic.P256(), true, "ca", nil, nil)
		leaf := keyPairOnCurve(elliptic.P256(), false, "cluster-rw", names, oldCA)

		newCA := keyPairOnCurve(elliptic.P384(), true, "ca", nil, nil)
		caKey, err := newCA.ParseECPrivateKey()
		Expect(err).ToNot(HaveOccurred())
		caCert, err := newCA.ParseCertificate()
		Expect(err).ToNot(HaveOccurred())

		Expect(leaf.RenewCertificate(caKey, caCert, names)).To(Succeed())

		cert, err := leaf.ParseCertificate()
		Expect(err).ToNot(HaveOccurred())
		Expect(cert.SignatureAlgorithm).To(Equal(x509.ECDSAWithSHA384))
		Expect(leaf.IsValid(newCA, nil)).To(Succeed())
	})

	It("renews a leaf when the DNS names change", func() {
		ca := keyPairOnCurve(elliptic.P256(), true, "ca", nil, nil)
		names := []string{"cluster-rw"}
		leaf := keyPairOnCurve(elliptic.P256(), false, "cluster-rw", names, ca)

		caKey, err := ca.ParseECPrivateKey()
		Expect(err).ToNot(HaveOccurred())
		caCert, err := ca.ParseCertificate()
		Expect(err).ToNot(HaveOccurred())

		newNames := append([]string{"another"}, names...)
		Expect(leaf.RenewCertificate(caKey, caCert, newNames)).To(Succeed())
		Expect(leaf.DoAltDNSNamesMatch(newNames)).To(BeTrue())
		Expect(leaf.IsValid(ca, nil)).To(Succeed())
	})
})

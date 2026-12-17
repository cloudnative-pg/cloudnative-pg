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

package postgres

import (
	"os"
	"path"
	"slices"

	"github.com/cloudnative-pg/machinery/pkg/fileutils"
	"github.com/thoas/go-funk"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/scheme"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("testing restore InitInfo methods", func() {
	tempDir, err := os.MkdirTemp("", "restore")
	Expect(err).ToNot(HaveOccurred())

	pgData := path.Join(tempDir, "postgres", "data", "pgdata")
	pgWal := path.Join(pgData, pgWalDirectory)
	newPgWal := path.Join(tempDir, "postgres", "wal", pgWalDirectory)

	AfterEach(func() {
		_ = fileutils.RemoveDirectoryContent(tempDir)
		_ = fileutils.RemoveFile(tempDir)
	})

	It("should correctly restore a custom PgWal folder without data", func(ctx SpecContext) {
		initInfo := InitInfo{
			PgData: pgData,
			PgWal:  newPgWal,
		}

		chg, err := initInfo.restoreCustomWalDir(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(chg).To(BeTrue())

		exists, err := fileutils.FileExists(newPgWal)
		Expect(err).ToNot(HaveOccurred())
		Expect(exists).To(BeTrue())
	})

	It("should correctly migrate an existing wal folder to the new one", func(ctx SpecContext) {
		initInfo := InitInfo{
			PgData: pgData,
			PgWal:  newPgWal,
		}

		fileNameAndContent := map[string]string{
			"000000010000000000000001":                 funk.RandomString(12),
			"000000010000000000000002":                 funk.RandomString(12),
			"000000010000000000000003":                 funk.RandomString(12),
			"000000010000000000000004":                 funk.RandomString(12),
			"000000010000000000000004.00000028.backup": funk.RandomString(12),
		}

		By("creating and seeding the pg_wal directory", func() {
			err := fileutils.EnsureDirectoryExists(pgWal)
			Expect(err).ToNot(HaveOccurred())
		})
		By("seeding the directory with random content", func() {
			for name, content := range fileNameAndContent {
				filePath := path.Join(pgWal, name)
				chg, err := fileutils.WriteStringToFile(filePath, content)
				Expect(err).ToNot(HaveOccurred())
				Expect(chg).To(BeTrue())
			}

			fileNames, err := fileutils.GetDirectoryContent(pgWal)

			GinkgoWriter.Println(fileNames)
			Expect(err).ToNot(HaveOccurred())
			Expect(fileNames).To(HaveLen(len(fileNameAndContent)))
		})

		By("executing the restore custom wal dir function", func() {
			chg, err := initInfo.restoreCustomWalDir(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(chg).To(BeTrue())
		})

		By("ensuring that the content was migrated", func() {
			files, err := fileutils.GetDirectoryContent(initInfo.PgWal)
			Expect(err).ToNot(HaveOccurred())
			Expect(files).To(HaveLen(len(fileNameAndContent)))
			GinkgoWriter.Println(files)

			for name, expectedContent := range fileNameAndContent {
				contained := slices.Contains(files, name)
				Expect(contained).To(BeTrue())
				contentInsideFile, err := fileutils.ReadFile(path.Join(newPgWal, name))
				Expect(err).ToNot(HaveOccurred())
				Expect(string(contentInsideFile)).To(Equal(expectedContent))
			}
		})

		By("ensuring that the new pg_wal has the symlink", func() {
			link, err := os.Readlink(pgWal)
			Expect(err).ToNot(HaveOccurred())
			Expect(link).To(Equal(newPgWal))
		})
	})

	It("should not do any changes if the symlink is already present", func(ctx SpecContext) {
		initInfo := InitInfo{
			PgData: pgData,
			PgWal:  newPgWal,
		}

		err := fileutils.EnsureDirectoryExists(newPgWal)
		Expect(err).ToNot(HaveOccurred())

		err = fileutils.EnsureDirectoryExists(pgData)
		Expect(err).ToNot(HaveOccurred())

		err = os.Symlink(newPgWal, pgWal)
		Expect(err).ToNot(HaveOccurred())

		chg, err := initInfo.restoreCustomWalDir(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(chg).To(BeFalse())
	})

	It("should not do any changes if pgWal is not set", func(ctx SpecContext) {
		initInfo := InitInfo{
			PgData: pgData,
		}
		chg, err := initInfo.restoreCustomWalDir(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(chg).To(BeFalse())
	})
})

var _ = Describe("getRestoreWalConfig", func() {
	It("delegates WAL recovery to the instance manager wal-restore command", func() {
		out := getRestoreWalConfig()

		// restore_command must invoke the in-tree controller rather than
		// barman-cloud directly: the recovery source store and credentials are
		// provided through the local webserver cache instead of being embedded
		// in (and shell-quoted into) the command line.
		Expect(out).To(ContainSubstring("/controller/manager wal-restore"))
		Expect(out).To(ContainSubstring("%f"))
		Expect(out).To(ContainSubstring("%p"))
		Expect(out).To(ContainSubstring("recovery_target_action"))
		Expect(out).To(ContainSubstring("promote"))
		Expect(out).ToNot(ContainSubstring("barman-cloud-wal-restore"))
	})
})

var _ = Describe("writeBackupLabelAndTablespaceMap", func() {
	It("writes the backup_label and tablespace_map files when given", func() {
		pgData := GinkgoT().TempDir()
		info := InitInfo{
			PgData:            pgData,
			BackupLabelFile:   []byte("backup label"),
			TablespaceMapFile: []byte("tablespace map"),
		}

		Expect(info.writeBackupLabelAndTablespaceMap()).To(Succeed())

		backupLabel, err := os.ReadFile(path.Join(pgData, "backup_label")) //nolint:gosec
		Expect(err).ToNot(HaveOccurred())
		Expect(string(backupLabel)).To(Equal("backup label"))
		tablespaceMap, err := os.ReadFile(path.Join(pgData, "tablespace_map")) //nolint:gosec
		Expect(err).ToNot(HaveOccurred())
		Expect(string(tablespaceMap)).To(Equal("tablespace map"))
	})

	It("writes nothing when they are not given", func() {
		pgData := GinkgoT().TempDir()
		info := InitInfo{PgData: pgData}

		Expect(info.writeBackupLabelAndTablespaceMap()).To(Succeed())

		entries, err := os.ReadDir(pgData)
		Expect(err).ToNot(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
})

var _ = Describe("restoreCustomWalDir without a WAL volume", func() {
	var pgData, pgDataWal string

	BeforeEach(func() {
		pgData = GinkgoT().TempDir()
		pgDataWal = path.Join(pgData, pgWalDirectory)
	})

	It("replaces the symlink to a missing WAL volume with a directory", func(ctx SpecContext) {
		Expect(os.Symlink(path.Join(pgData, "missing", pgWalDirectory), pgDataWal)).To(Succeed())

		changed, err := InitInfo{PgData: pgData}.restoreCustomWalDir(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeTrue())

		walInfo, err := os.Lstat(pgDataWal)
		Expect(err).ToNot(HaveOccurred())
		Expect(walInfo.IsDir()).To(BeTrue())
		Expect(walInfo.Mode().Perm()).To(Equal(os.FileMode(0o700)))
	})

	It("leaves a symlink to an existing directory alone", func(ctx SpecContext) {
		target := GinkgoT().TempDir()
		Expect(os.Symlink(target, pgDataWal)).To(Succeed())

		changed, err := InitInfo{PgData: pgData}.restoreCustomWalDir(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeFalse())

		link, err := os.Readlink(pgDataWal)
		Expect(err).ToNot(HaveOccurred())
		Expect(link).To(Equal(target))
	})

	It("leaves a pg_wal directory alone", func(ctx SpecContext) {
		Expect(os.Mkdir(pgDataWal, 0o700)).To(Succeed())
		Expect(os.WriteFile(path.Join(pgDataWal, "000000010000000000000001"), []byte("wal"), 0o600)).To(Succeed())

		changed, err := InitInfo{PgData: pgData}.restoreCustomWalDir(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(path.Join(pgDataWal, "000000010000000000000001")).To(BeAnExistingFile())
	})

	It("does nothing when there is no pg_wal", func(ctx SpecContext) {
		changed, err := InitInfo{PgData: pgData}.restoreCustomWalDir(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(pgDataWal).ToNot(BeAnExistingFile())
	})
})

var _ = Describe("recovery through the native Barman Cloud support", func() {
	const (
		namespace   = "default"
		clusterName = "cluster-example"
		sourceName  = "origin"
	)

	newClient := func(plugin *apiv1.PluginConfiguration) client.Client {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{Source: sourceName},
				},
				ExternalClusters: []apiv1.ExternalCluster{{
					Name:                sourceName,
					BarmanObjectStore:   &apiv1.BarmanObjectStoreConfiguration{DestinationPath: "s3://bucket/path"},
					PluginConfiguration: plugin,
				}},
			},
		}
		return fake.NewClientBuilder().
			WithScheme(scheme.BuildWithAllKnownScheme()).
			WithObjects(cluster).
			Build()
	}

	newInitInfo := func() InitInfo {
		return InitInfo{
			ClusterName: clusterName,
			Namespace:   namespace,
			PgData:      GinkgoT().TempDir(),
		}
	}

	It("fails a recovery from an object store", func(ctx SpecContext) {
		Expect(newInitInfo().Restore(ctx, newClient(nil))).To(MatchError(ErrNativeBarmanCloudRemoved))
	})

	It("fails a recovery from a snapshot taking the WAL files from an object store", func(ctx SpecContext) {
		Expect(newInitInfo().RestoreSnapshot(ctx, newClient(nil), false)).
			To(MatchError(ErrNativeBarmanCloudRemoved))
	})

	It("hands the recovery to the plugin when the source has one", func(ctx SpecContext) {
		plugin := &apiv1.PluginConfiguration{Name: "barman-cloud.cloudnative-pg.io"}
		err := newInitInfo().Restore(ctx, newClient(plugin))
		Expect(err).To(MatchError(ContainSubstring("restore job hooks")))
		Expect(err).ToNot(MatchError(ErrNativeBarmanCloudRemoved))
	})
})

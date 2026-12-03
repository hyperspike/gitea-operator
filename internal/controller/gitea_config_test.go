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
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

const (
	sectionMailer  = "mailer"
	sectionService = "service"
	indexerBleve   = "bleve"
	indexerElastic = "elasticsearch"
	iniTrue        = "true"
	iniToken       = "token"
	keyPasswd      = "PASSWD"
	sectionIndexer = "indexer"
	sectionServer  = "server"
)

var _ = Describe("Gitea config", func() {
	Describe("indexerSvc", func() {
		DescribeTable("renders the [indexer] section",
			func(spec *hyperspikeiov1.IndexerSpec, want string) {
				Expect(indexerSvc(spec, "http://u:p@search:9200")).To(Equal(want))
			},
			Entry("unset, as before spec.indexer", nil, "ISSUE_INDEXER_TYPE=db"),
			Entry("defaults", &hyperspikeiov1.IndexerSpec{}, "ISSUE_INDEXER_TYPE=db"),
			Entry("bleve for both", &hyperspikeiov1.IndexerSpec{Issues: indexerBleve, Code: indexerBleve},
				"ISSUE_INDEXER_TYPE=bleve\nREPO_INDEXER_ENABLED=true\nREPO_INDEXER_TYPE=bleve"),
			Entry("meilisearch issues", &hyperspikeiov1.IndexerSpec{Issues: "meilisearch", Code: "off"},
				"ISSUE_INDEXER_TYPE=meilisearch\nISSUE_INDEXER_CONN_STR=http://u:p@search:9200"),
			Entry("elasticsearch for both", &hyperspikeiov1.IndexerSpec{Issues: indexerElastic, Code: indexerElastic},
				"ISSUE_INDEXER_TYPE=elasticsearch\nISSUE_INDEXER_CONN_STR=http://u:p@search:9200\n"+
					"REPO_INDEXER_ENABLED=true\nREPO_INDEXER_TYPE=elasticsearch\nREPO_INDEXER_CONN_STR=http://u:p@search:9200"),
		)
	})

	Describe("mergeSettings", func() {
		It("replaces the operator's value, appends new keys and maps DEFAULT to the root", func() {
			sections := map[string]string{
				rootSection: "",
				Metrics:     "ENABLED=true\nENABLED_ISSUE_BY_LABEL=false",
			}
			mergeSettings(sections, []configSetting{
				{section: Metrics, key: "ENABLED_ISSUE_BY_LABEL", value: iniTrue},
				{section: Metrics, key: "TOKEN", value: "t=k"},
				{section: sectionService, key: "DISABLE_REGISTRATION", value: iniTrue},
				{section: "default", key: "APP_NAME", value: "Forge"},
			})
			Expect(sections).To(Equal(map[string]string{
				rootSection:    "APP_NAME=Forge",
				Metrics:        "ENABLED=true\nENABLED_ISSUE_BY_LABEL=true\nTOKEN=t=k",
				sectionService: "DISABLE_REGISTRATION=true",
			}))
		})
	})

	Describe("ownedKey", func() {
		plain := &hyperspikeiov1.Gitea{}
		DescribeTable("owns the operator's settings",
			func(section, key string) { Expect(ownedKey(plain, section, key)).NotTo(BeEmpty()) },
			Entry("database", "database", "HOST"),
			Entry("storage", "storage", "SERVE_DIRECT"),
			Entry("storage.*", "storage.lfs", "PATH"),
			Entry("minio anywhere", "attachment", "MINIO_BUCKET"),
			Entry("azure blob anywhere", "attachment", "AZURE_BLOB_CONTAINER"),
			Entry("storage type anywhere", "lfs", "STORAGE_TYPE"),
			Entry("root url", sectionServer, "ROOT_URL"),
			Entry("listen address", sectionServer, "HTTP_ADDR"),
			Entry("ssh switch", sectionServer, "DISABLE_SSH"),
			Entry("per-queue backend", "queue.issue_indexer", "TYPE"),
			Entry("install lock", "security", "INSTALL_LOCK"),
			Entry("indexer type", sectionIndexer, "ISSUE_INDEXER_TYPE"),
		)
		DescribeTable("leaves the rest to the user",
			func(section, key string) { Expect(ownedKey(plain, section, key)).To(BeEmpty()) },
			Entry(sectionService, sectionService, "DISABLE_REGISTRATION"),
			Entry("attachment size", "attachment", "MAX_SIZE"),
			Entry("indexer name", sectionIndexer, "ISSUE_INDEXER_NAME"),
			Entry("mailer without smtp", sectionMailer, keyPasswd),
			Entry("metrics without prometheus", Metrics, "ENABLED"),
			Entry("root app name", "default", "APP_NAME"),
			Entry("metrics token without prometheus", Metrics, "TOKEN"),
			Entry("per-queue length", "queue.issue_indexer", "LENGTH"),
		)
		It("owns the mailer with spec.smtp and metrics with spec.prometheus", func() {
			g := &hyperspikeiov1.Gitea{Spec: hyperspikeiov1.GiteaSpec{SMTP: &hyperspikeiov1.SMTPSpec{}, Prometheus: true}}
			Expect(ownedKey(g, sectionMailer, keyPasswd)).To(ContainSubstring("spec.smtp"))
			Expect(ownedKey(g, sectionService, "ENABLE_NOTIFY_MAIL")).To(ContainSubstring("spec.smtp"))
			Expect(ownedKey(g, sectionService, "DISABLE_REGISTRATION")).To(BeEmpty())
			Expect(ownedKey(g, Metrics, "ENABLED")).To(ContainSubstring("spec.prometheus"))
			Expect(ownedKey(g, Metrics, "TOKEN")).To(ContainSubstring("spec.prometheus"))
		})
	})

	// The CRD's CEL rules restate the owned settings; these specs keep the
	// two lists in step.
	Describe("CEL", func() {
		ctx := context.Background()
		const name = "config-cel"
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		ref := corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "k"}

		BeforeEach(func() { newGitea(ctx, name) })
		AfterEach(func() {
			cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		})

		update := func(mutate func(*hyperspikeiov1.GiteaSpec)) error {
			g := &hyperspikeiov1.Gitea{}
			Expect(k8sClient.Get(ctx, key, g)).To(Succeed())
			mutate(&g.Spec)
			return k8sClient.Update(ctx, g)
		}
		rejected := func(mutate func(*hyperspikeiov1.GiteaSpec)) {
			GinkgoHelper()
			err := update(mutate)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "want Invalid, got %v", err)
		}
		// owned lists every setting the Go list owns, in the case the user
		// might write it, so the CEL rules are checked case-insensitively.
		owned := func() [][2]string {
			var out [][2]string
			for section, keys := range ownedKeys {
				for _, k := range keys {
					out = append(out, [2]string{section, strings.ToLower(k)})
				}
			}
			for _, s := range ownedSections {
				out = append(out, [2]string{strings.ToUpper(s), "ANY"})
			}
			out = append(out, [2]string{ownedSectionPrefix + "lfs", "PATH"})
			for _, k := range ownedKeys["queue"] {
				out = append(out, [2]string{ownedQueuePrefix + "issue_indexer", k})
			}
			for _, k := range ownedAnyKeys {
				out = append(out, [2]string{"attachment", k})
			}
			for _, p := range ownedAnyKeyPrefixes {
				out = append(out, [2]string{"picture", p + "CONTAINER"})
			}
			return out
		}

		It("rejects every owned setting in config and configFrom", func() {
			for _, o := range owned() {
				By("[" + o[0] + "] " + o[1])
				Expect(ownedKey(&hyperspikeiov1.Gitea{}, strings.ToLower(o[0]), strings.ToUpper(o[1]))).NotTo(BeEmpty())
				rejected(func(s *hyperspikeiov1.GiteaSpec) {
					s.Config = []hyperspikeiov1.ConfigSection{{Section: o[0], Settings: map[string]string{o[1]: "x"}}}
				})
				rejected(func(s *hyperspikeiov1.GiteaSpec) {
					s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: o[0], Key: o[1], SecretKeyRef: ref}}
				})
			}
		})

		It("rejects the mailer with smtp and metrics ENABLED with prometheus", func() {
			smtp := &hyperspikeiov1.SMTPSpec{Host: "relay", From: testFrom}
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.SMTP = smtp
				s.Config = []hyperspikeiov1.ConfigSection{{Section: "Mailer", Settings: map[string]string{"FROM": "x"}}}
			})
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.SMTP = smtp
				s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: sectionService, Key: "enable_notify_mail", SecretKeyRef: ref}}
			})
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.Prometheus = true
				s.Config = []hyperspikeiov1.ConfigSection{{Section: Metrics, Settings: map[string]string{"enabled": "false"}}}
			})
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.Prometheus = true
				s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: Metrics, Key: iniToken, SecretKeyRef: ref}}
			})
			Expect(update(func(s *hyperspikeiov1.GiteaSpec) {
				s.Config = []hyperspikeiov1.ConfigSection{{Section: sectionMailer, Settings: map[string]string{"FROM": "x"}}, {Section: Metrics, Settings: map[string]string{"ENABLED": iniTrue}}, {Section: sectionService, Settings: map[string]string{"DISABLE_REGISTRATION": iniTrue}}, {Section: "DEFAULT", Settings: map[string]string{"APP_NAME": "Forge"}}}
				s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: sectionMailer, Key: keyPasswd, SecretKeyRef: ref}}
			})).To(Succeed())
		})

		It("rejects names the forge would decode into others", func() {
			for _, c := range []hyperspikeiov1.ConfigSection{
				{Section: "storage_0X2E_lfs", Settings: map[string]string{"PATH": "x"}},
				{Section: "security", Settings: map[string]string{"INSTALL_0x5f_LOCK": "false"}},
				{Section: rootSection, Settings: map[string]string{"RUN_USER": "root"}},
				{Section: "a__b", Settings: map[string]string{"X": "y"}},
				{Section: "ui", Settings: map[string]string{"A__B": "y"}},
				{Section: "ui", Settings: map[string]string{"_A": "y"}},
			} {
				By(c.Section)
				rejected(func(s *hyperspikeiov1.GiteaSpec) { s.Config = []hyperspikeiov1.ConfigSection{c} })
			}
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: "security", Key: "INSTALL_0X5F_LOCK", SecretKeyRef: ref}}
			})
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: "storage_0x2e_lfs", Key: "PATH", SecretKeyRef: ref}}
			})
		})

		It("needs indexer.url exactly when a backend is a service", func() {
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.Indexer = &hyperspikeiov1.IndexerSpec{Issues: indexerElastic}
			})
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.Indexer = &hyperspikeiov1.IndexerSpec{Issues: indexerBleve, URL: &ref}
			})
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				s.Indexer = &hyperspikeiov1.IndexerSpec{Issues: "meilisearch", Code: indexerElastic, URL: &ref}
			})
			rejected(func(s *hyperspikeiov1.GiteaSpec) {
				optional := ref
				optional.Optional = new(true)
				s.Indexer = &hyperspikeiov1.IndexerSpec{Issues: indexerElastic, URL: &optional}
			})
			Expect(update(func(s *hyperspikeiov1.GiteaSpec) {
				s.Indexer = &hyperspikeiov1.IndexerSpec{Issues: indexerBleve, Code: indexerElastic, URL: &ref}
			})).To(Succeed())
		})
	})

	Describe("userConfig", func() {
		ctx := context.Background()
		const name = "config-test"
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		var (
			r        *GiteaReconciler
			recorder *events.FakeRecorder
			gitea    *hyperspikeiov1.Gitea
		)
		ref := func(k string) corev1.SecretKeySelector {
			return corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: name + "-values"}, Key: k}
		}
		withSpec := func(mutate func(*hyperspikeiov1.GiteaSpec)) {
			status := gitea.Status.DeepCopy()
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
			mutate(&gitea.Spec)
			Expect(k8sClient.Update(ctx, gitea)).To(Succeed())
			gitea.Status = *status
		}
		createSecret := func(data map[string]string) {
			s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-values", Namespace: DEFAULT}, StringData: data}
			Expect(k8sClient.Create(ctx, s)).To(Succeed())
		}
		condition := func() *metav1.Condition {
			return meta.FindStatusCondition(gitea.Status.Conditions, conditionConfigReady)
		}

		BeforeEach(func() {
			recorder = events.NewFakeRecorder(10)
			r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder}
			newGitea(ctx, name)
			gitea = &hyperspikeiov1.Gitea{}
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
		})
		AfterEach(func() {
			cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-values", Namespace: DEFAULT}})
			cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		})

		It("writes the default indexer and no condition without user config", func() {
			sections := map[string]string{}
			ok, err := r.userConfig(ctx, gitea, sections)
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())
			Expect(sections).To(Equal(map[string]string{sectionIndexer: "ISSUE_INDEXER_TYPE=db"}))
			Expect(condition()).To(BeNil())
		})

		It("merges config, configFrom and the indexer URL", func() {
			createSecret(map[string]string{"passwd": "s3cr=t", "url": "http://elastic:pw@es:9200"})
			withSpec(func(s *hyperspikeiov1.GiteaSpec) {
				s.Config = []hyperspikeiov1.ConfigSection{{Section: sectionService, Settings: map[string]string{"disable_registration": iniTrue}}, {Section: sectionIndexer, Settings: map[string]string{"ISSUE_INDEXER_NAME": "forge_issues"}}}
				s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: sectionMailer, Key: keyPasswd, SecretKeyRef: ref("passwd")}}
				url := ref("url")
				s.Indexer = &hyperspikeiov1.IndexerSpec{Issues: indexerElastic, Code: indexerBleve, URL: &url}
			})
			sections := map[string]string{sectionService: "ENABLE_NOTIFY_MAIL=true"}
			ok, err := r.userConfig(ctx, gitea, sections)
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())
			Expect(sections).To(Equal(map[string]string{
				sectionService: "ENABLE_NOTIFY_MAIL=true\nDISABLE_REGISTRATION=true",
				sectionMailer:  "PASSWD=s3cr=t",
				sectionIndexer: "ISSUE_INDEXER_TYPE=elasticsearch\nISSUE_INDEXER_CONN_STR=http://elastic:pw@es:9200\n" +
					"REPO_INDEXER_ENABLED=true\nREPO_INDEXER_TYPE=bleve\nISSUE_INDEXER_NAME=forge_issues",
			}))
			Expect(condition().Status).To(Equal(metav1.ConditionTrue))
			Expect(condition().Message).To(Equal("3 setting(s) applied; issue search on elasticsearch, code search bleve"))
		})

		It("skips an optional configFrom whose secret is missing", func() {
			withSpec(func(s *hyperspikeiov1.GiteaSpec) {
				missing := ref("passwd")
				missing.Optional = new(true)
				s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: sectionMailer, Key: keyPasswd, SecretKeyRef: missing}}
			})
			sections := map[string]string{}
			ok, err := r.userConfig(ctx, gitea, sections)
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())
			Expect(sections).NotTo(HaveKey(sectionMailer))
			Expect(condition().Status).To(Equal(metav1.ConditionTrue))
		})

		It("holds the running pod's user settings and indexer over fresh operator sections", func() {
			inline := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name + "-inline-config", Namespace: DEFAULT},
				StringData: map[string]string{
					rootSection:    "APP_NAME=Forge",
					sectionServer:  "ROOT_URL=https://old\nLANDING_PAGE=explore",
					"storage":      "MINIO_ACCESS_KEY_ID=old",
					sectionIndexer: "ISSUE_INDEXER_TYPE=bleve",
					sectionService: "DISABLE_REGISTRATION=true",
				},
			}
			Expect(k8sClient.Create(ctx, inline)).To(Succeed())
			DeferCleanup(func() { cleanup(ctx, inline) })
			sections := map[string]string{
				rootSection:   "",
				sectionServer: "ROOT_URL=https://new",
				"storage":     "MINIO_ACCESS_KEY_ID=rotated",
			}
			held, err := r.heldUserConfig(ctx, gitea, sections)
			Expect(err).NotTo(HaveOccurred())
			Expect(held).To(BeTrue())
			Expect(sections).To(Equal(map[string]string{
				rootSection:    "APP_NAME=Forge",
				sectionServer:  "ROOT_URL=https://new\nLANDING_PAGE=explore",
				"storage":      "MINIO_ACCESS_KEY_ID=rotated",
				sectionIndexer: "ISSUE_INDEXER_TYPE=bleve",
				sectionService: "DISABLE_REGISTRATION=true",
			}))
		})

		It("holds nothing before the first inline config", func() {
			held, err := r.heldUserConfig(ctx, gitea, map[string]string{})
			Expect(err).NotTo(HaveOccurred())
			Expect(held).To(BeFalse())
		})

		DescribeTable("rejects names the forge would decode into others",
			func(section, key string) {
				g := &hyperspikeiov1.Gitea{Spec: hyperspikeiov1.GiteaSpec{Config: []hyperspikeiov1.ConfigSection{
					{Section: section, Settings: map[string]string{key: "x"}},
				}}}
				_, err := r.userSettings(ctx, g)
				Expect(err).To(MatchError(errUserInput))
			},
			Entry("an escaped section", "storage_0X2E_lfs", "PATH"),
			Entry("an escaped key", "security", "INSTALL_0X5F_LOCK"),
			Entry("the inline root section", rootSection, "RUN_USER"),
			Entry("a double underscore", "ui", "A__B"),
			Entry("a trailing underscore", "ui_", "A"),
			Entry("a space", "ui", "THE MES"),
		)

		It("holds the config and reports a missing secret", func() {
			withSpec(func(s *hyperspikeiov1.GiteaSpec) {
				s.ConfigFrom = []hyperspikeiov1.ConfigFromSource{{Section: sectionMailer, Key: keyPasswd, SecretKeyRef: ref("passwd")}}
			})
			sections := map[string]string{sectionServer: "ROOT_URL=x"}
			ok, err := r.userConfig(ctx, gitea, sections)
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeFalse())
			Expect(sections).To(Equal(map[string]string{sectionServer: "ROOT_URL=x"}))
			Expect(condition().Status).To(Equal(metav1.ConditionFalse))
			Expect(condition().Message).To(ContainSubstring(`spec.configFrom[mailer][PASSWD]`))
			Expect(condition().Message).To(ContainSubstring(`secret "` + name + `-values" not found`))
			Expect(meta.IsStatusConditionFalse(gitea.Status.Conditions, conditionReady)).To(BeTrue())
			Expect(recorder.Events).To(Receive(ContainSubstring("Warning " + reasonConfigInvalid)))
		})

		DescribeTable("reports config the CRD lets through but app.ini can't take",
			func(config []hyperspikeiov1.ConfigSection, want string) {
				withSpec(func(s *hyperspikeiov1.GiteaSpec) { s.Config = config })
				ok, err := r.userConfig(ctx, gitea, map[string]string{})
				Expect(err).NotTo(HaveOccurred())
				Expect(ok).To(BeFalse())
				Expect(condition().Message).To(ContainSubstring(want))
			},
			Entry("a line break", []hyperspikeiov1.ConfigSection{{Section: "ui", Settings: map[string]string{"THEMES": "a\nb"}}}, "line break"),
			Entry("a key set twice", []hyperspikeiov1.ConfigSection{{Section: "ui", Settings: map[string]string{"themes": "a", "THEMES": "b"}}}, "set the same key"),
			Entry("a key set in two spellings of a section", []hyperspikeiov1.ConfigSection{
				{Section: "ui", Settings: map[string]string{"THEMES": "a"}},
				{Section: "UI", Settings: map[string]string{"THEMES": "b"}},
			}, "set the same key"),
		)
	})
})

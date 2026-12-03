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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

const testFrom = "git@example.com"

var _ = Describe("Gitea mailer", func() {
	Describe("rendering", func() {
		DescribeTable("defaults the port from the protocol",
			func(protocol string, port int32, want string) {
				spec := &hyperspikeiov1.SMTPSpec{Host: "mail.example.com", From: testFrom, Protocol: protocol, Port: port}
				Expect(mailerSvc(spec, "", "")).To(ContainSubstring("\nSMTP_PORT=" + want + "\n"))
			},
			Entry("smtps", "smtps", int32(0), "465"),
			Entry("starttls", "smtp+starttls", int32(0), "587"),
			Entry("unset protocol", "", int32(0), "587"),
			Entry("plain smtp", "smtp", int32(0), "25"),
			Entry("explicit port", "smtps", int32(2465), "2465"),
		)

		It("renders the full mailer section", func() {
			spec := &hyperspikeiov1.SMTPSpec{
				Host: "mail.example.com", From: "Gitea <git@example.com>", Protocol: "smtps", SkipVerify: true,
			}
			Expect(mailerSvc(spec, "bot", "p=ss#word")).To(Equal(`ENABLED=true
PROTOCOL=smtps
SMTP_ADDR=mail.example.com
SMTP_PORT=465
FROM=Gitea <git@example.com>
USER=bot
PASSWD=p=ss#word
FORCE_TRUST_SERVER_CERT=true`))
		})

		It("omits credentials for unauthenticated servers", func() {
			spec := &hyperspikeiov1.SMTPSpec{Host: "relay", From: testFrom}
			Expect(mailerSvc(spec, "", "")).NotTo(ContainSubstring("USER="))
			Expect(mailerSvc(spec, "", "")).NotTo(ContainSubstring("PASSWD="))
		})

		It("enables mail notifications unless turned off", func() {
			Expect(serviceSvc(&hyperspikeiov1.SMTPSpec{})).To(Equal("ENABLE_NOTIFY_MAIL=true"))
			Expect(serviceSvc(&hyperspikeiov1.SMTPSpec{NotifyMail: ptr.To(false)})).To(Equal("ENABLE_NOTIFY_MAIL=false"))
		})

		DescribeTable("rejects values the config format can't hold",
			func(v string) { Expect(configValue("password", v)).To(MatchError(errSMTPCredentials)) },
			Entry("newline", "a\nb"),
			Entry("carriage return", "a\rb"),
			Entry("leading space", " ab"),
			Entry("trailing space", "ab "),
		)

		It("accepts values with symbols", func() {
			Expect(configValue("password", `p=ss#wo;rd"'$`)).To(Succeed())
		})
	})

	Describe("mailerConfig", func() {
		ctx := context.Background()
		const name = "mailer-test"
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		var (
			r        *GiteaReconciler
			recorder *events.FakeRecorder
			gitea    *hyperspikeiov1.Gitea
		)
		ref := func(key string) *corev1.SecretKeySelector {
			return &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: name + "-smtp"}, Key: key}
		}
		// withSMTP changes the spec, keeping the status mailerConfig built in
		// memory, as a reconcile would.
		withSMTP := func(spec *hyperspikeiov1.SMTPSpec) {
			status := gitea.Status.DeepCopy()
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
			gitea.Spec.SMTP = spec
			Expect(k8sClient.Update(ctx, gitea)).To(Succeed())
			gitea.Status = *status
		}
		createSecret := func(data map[string]string) {
			s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-smtp", Namespace: DEFAULT}, StringData: data}
			Expect(k8sClient.Create(ctx, s)).To(Succeed())
		}
		mailerCondition := func() *metav1.Condition {
			return meta.FindStatusCondition(gitea.Status.Conditions, conditionMailerReady)
		}
		authenticated := &hyperspikeiov1.SMTPSpec{
			Host: "mail.example.com", From: testFrom, User: ref("user"), Password: ref("password"),
		}

		BeforeEach(func() {
			recorder = events.NewFakeRecorder(10)
			r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder}
			newGitea(ctx, name)
			gitea = &hyperspikeiov1.Gitea{}
		})

		AfterEach(func() {
			cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-smtp", Namespace: DEFAULT}})
			cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		})

		It("is a no-op without spec.smtp", func() {
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
			sections, err := r.mailerConfig(ctx, gitea)
			Expect(err).NotTo(HaveOccurred())
			Expect(sections).To(BeEmpty())
			Expect(mailerCondition()).To(BeNil())
		})

		It("renders credentials from the referenced secret", func() {
			createSecret(map[string]string{"user": "bot", "password": "s3cret"})
			withSMTP(authenticated)

			sections, err := r.mailerConfig(ctx, gitea)
			Expect(err).NotTo(HaveOccurred())
			Expect(sections["mailer"]).To(ContainSubstring("USER=bot\nPASSWD=s3cret"))
			Expect(sections["service"]).To(Equal("ENABLE_NOTIFY_MAIL=true"))
			Expect(mailerCondition().Status).To(Equal(metav1.ConditionTrue))
		})

		It("picks up a rotated password", func() {
			createSecret(map[string]string{"user": "bot", "password": "old"})
			withSMTP(authenticated)
			sections, err := r.mailerConfig(ctx, gitea)
			Expect(err).NotTo(HaveOccurred())
			Expect(sections["mailer"]).To(ContainSubstring("PASSWD=old"))

			secret := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name + "-smtp", Namespace: DEFAULT}, secret)).To(Succeed())
			secret.Data["password"] = []byte("new")
			Expect(k8sClient.Update(ctx, secret)).To(Succeed())

			sections, err = r.mailerConfig(ctx, gitea)
			Expect(err).NotTo(HaveOccurred())
			Expect(sections["mailer"]).To(ContainSubstring("PASSWD=new"))
		})

		It("leaves mail off and reports a missing secret instead of failing", func() {
			withSMTP(authenticated)

			sections, err := r.mailerConfig(ctx, gitea)
			Expect(err).NotTo(HaveOccurred())
			Expect(sections).To(BeEmpty())
			cond := mailerCondition()
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal("InvalidCredentials"))
			Expect(cond.Message).To(ContainSubstring(`secret "` + name + `-smtp" not found`))
			Expect(recorder.Events).To(Receive(ContainSubstring("Warning MailerNotConfigured")))
		})

		It("reports a password the config can't hold", func() {
			createSecret(map[string]string{"user": "bot", "password": "line\nbreak"})
			withSMTP(authenticated)

			_, err := r.mailerConfig(ctx, gitea)
			Expect(err).NotTo(HaveOccurred())
			Expect(mailerCondition().Message).To(ContainSubstring("password contains a line break"))
		})

		It("clears its condition when spec.smtp is removed", func() {
			withSMTP(&hyperspikeiov1.SMTPSpec{Host: "relay", From: testFrom})
			_, err := r.mailerConfig(ctx, gitea)
			Expect(err).NotTo(HaveOccurred())
			Expect(mailerCondition()).NotTo(BeNil())

			withSMTP(nil)
			_, err = r.mailerConfig(ctx, gitea)
			Expect(err).NotTo(HaveOccurred())
			Expect(mailerCondition()).To(BeNil())
		})

		It("requires user and password together", func() {
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
			gitea.Spec.SMTP = &hyperspikeiov1.SMTPSpec{Host: "relay", From: testFrom, User: ref("user")}
			err := k8sClient.Update(ctx, gitea)
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err).To(MatchError(ContainSubstring("user and password must be set together")))
		})
	})
})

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
	"errors"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// conditionMailerReady reports whether spec.smtp has been applied.
const conditionMailerReady = "MailerReady"

// errUserInput marks config problems the user has to fix (a missing Secret
// or key, a value app.ini can't hold, or a setting the operator owns), as
// opposed to transient API errors.
var errUserInput = errors.New("invalid config")

// secretMissingError is the errUserInput for a referenced Secret, or key in
// it, that doesn't exist, which an optional reference allows.
type secretMissingError struct{ msg string }

func (e *secretMissingError) Error() string { return errUserInput.Error() + ": " + e.msg }
func (e *secretMissingError) Unwrap() error { return errUserInput }

func smtpPort(spec *hyperv1.SMTPSpec) int32 {
	if spec.Port != 0 {
		return spec.Port
	}
	switch spec.Protocol {
	case "smtps":
		return 465
	case "smtp":
		return 25
	default:
		return 587
	}
}

func smtpProtocol(spec *hyperv1.SMTPSpec) string {
	if spec.Protocol == "" {
		return "smtp+starttls"
	}
	return spec.Protocol
}

// mailerSvc renders the [mailer] section of app.ini.
func mailerSvc(spec *hyperv1.SMTPSpec, user, password string) string {
	lines := []string{
		"ENABLED=true",
		"PROTOCOL=" + smtpProtocol(spec),
		"SMTP_ADDR=" + spec.Host,
		"SMTP_PORT=" + strconv.Itoa(int(smtpPort(spec))),
		"FROM=" + spec.From,
	}
	if user != "" {
		lines = append(lines, "USER="+user, "PASSWD="+password)
	}
	if spec.SkipVerify {
		lines = append(lines, "FORCE_TRUST_SERVER_CERT=true")
	}
	return strings.Join(lines, "\n")
}

// serviceSvc renders the [service] section of app.ini.
func serviceSvc(spec *hyperv1.SMTPSpec) string {
	notify := spec.NotifyMail == nil || *spec.NotifyMail
	return "ENABLE_NOTIFY_MAIL=" + strconv.FormatBool(notify)
}

// configValue checks that v survives the env-to-ini conversion, which reads
// config line by line and trims surrounding whitespace.
func configValue(what, v string) error {
	if strings.ContainsAny(v, "\r\n") {
		return fmt.Errorf("%w: %s contains a line break", errUserInput, what)
	}
	if strings.TrimSpace(v) != v {
		return fmt.Errorf("%w: %s has leading or trailing whitespace", errUserInput, what)
	}
	return nil
}

func (r *GiteaReconciler) secretValue(ctx context.Context, ns string, ref *corev1.SecretKeySelector) (string, error) {
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ns}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return "", &secretMissingError{fmt.Sprintf("secret %q not found", ref.Name)}
		}
		return "", err
	}
	v, ok := secret.Data[ref.Key]
	if !ok || len(v) == 0 {
		return "", &secretMissingError{fmt.Sprintf("secret %q has no key %q", ref.Name, ref.Key)}
	}
	return string(v), nil
}

// mailerConfig returns the app.ini sections for spec.smtp, keyed by section
// name, and records the MailerReady condition. When the credentials can't be
// used, it returns no sections, so Gitea runs without mail rather than not at
// all; the referenced Secrets are watched, so fixing them reconciles the
// Gitea again. Other errors are returned.
func (r *GiteaReconciler) mailerConfig(ctx context.Context, gitea *hyperv1.Gitea) (sections map[string]string, err error) {
	spec := gitea.Spec.SMTP
	if spec == nil {
		meta.RemoveStatusCondition(&gitea.Status.Conditions, conditionMailerReady)
		return nil, nil
	}

	var user, password string
	if spec.User != nil && spec.Password != nil {
		user, err = r.secretValue(ctx, gitea.Namespace, spec.User)
		if err == nil {
			err = configValue("user", user)
		}
		if err == nil {
			password, err = r.secretValue(ctx, gitea.Namespace, spec.Password)
		}
		if err == nil {
			err = configValue("password", password)
		}
	}
	if errors.Is(err, errUserInput) {
		msg := err.Error()
		if !meta.IsStatusConditionPresentAndEqual(gitea.Status.Conditions, conditionMailerReady, metav1.ConditionFalse) {
			r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, "MailerNotConfigured", "Configure", "%s", msg)
		}
		markGitea(gitea, conditionMailerReady, metav1.ConditionFalse, "InvalidCredentials", msg)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	sections = map[string]string{
		"mailer":  mailerSvc(spec, user, password),
		"service": serviceSvc(spec),
	}
	msg := fmt.Sprintf("sending mail via %s:%d", spec.Host, smtpPort(spec))
	markGitea(gitea, conditionMailerReady, metav1.ConditionTrue, "Configured", msg)
	return sections, nil
}

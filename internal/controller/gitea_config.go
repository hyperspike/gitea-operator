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
	"maps"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// conditionConfigReady reports whether spec.config, spec.configFrom and
// spec.indexer have been applied.
const conditionConfigReady = "ConfigReady"

// reasonConfigInvalid is Ready's reason while the user's config can't be
// applied.
const reasonConfigInvalid = "ConfigInvalid"

// rootConfigSection is spec.config's name for app.ini's root section, and
// rootSection the inline-config file anvil reads it from.
const (
	rootConfigSection = "default"
	rootSection       = "_generals_"
)

// The app.ini settings the operator owns, which spec.config and
// spec.configFrom can't set. The CRD's CEL rules on GiteaSpec,
// ConfigSection and ConfigFromSource reject the same keys; the "Gitea config
// CEL" specs check the two lists agree. Sections are lower-case and keys upper-case,
// as the forge reads them.
var (
	// ownedSections are written whole: the database and object storage.
	ownedSections = []string{"database", "storage"}
	// ownedSectionPrefix covers the per-subsystem storage sections.
	ownedSectionPrefix = "storage."
	// ownedAnyKeys are owned in every section, since any section can point
	// a subsystem at object storage.
	ownedAnyKeys = []string{"STORAGE_TYPE"}
	// ownedAnyKeyPrefixes likewise cover the minio and Azure Blob settings.
	ownedAnyKeyPrefixes = []string{"MINIO_", "AZURE_BLOB_"}
	// ownedKeys are the settings the operator writes, or anvil generates,
	// per section. Changing them breaks the pod: its paths, ports, address,
	// secrets, and the backends it provisions or spec.indexer picks.
	ownedKeys = map[string][]string{
		rootConfigSection: {"RUN_USER", "WORK_PATH"},
		"server": {"APP_DATA_PATH", "DOMAIN", "ROOT_URL", "LOCAL_ROOT_URL", "HTTP_ADDR", "HTTP_PORT",
			"PROTOCOL", "REDIRECT_OTHER_PORT", "SSH_DOMAIN", "SSH_PORT", "SSH_LISTEN_HOST", "SSH_LISTEN_PORT",
			"START_SSH_SERVER", "DISABLE_SSH", "CERT_FILE", "KEY_FILE", "LFS_JWT_SECRET", "LFS_JWT_SECRET_URI"},
		"security":   {"INSTALL_LOCK", "SECRET_KEY", "SECRET_KEY_URI", "INTERNAL_TOKEN", "INTERNAL_TOKEN_URI"},
		"oauth2":     {"JWT_SECRET", "JWT_SECRET_URI"},
		"repository": {"ROOT"},
		"cache":      {"ADAPTER", "HOST"},
		"session":    {"PROVIDER", "PROVIDER_CONFIG"},
		// [queue.*] sections override the queue backend per queue.
		"queue": {"TYPE", "CONN_STR"},
		// Forgejo builds the connection string from the HOST, PROTOCOL,
		// USER and PASSWD keys when CONN_STR is absent.
		"indexer": {"ISSUE_INDEXER_TYPE", "ISSUE_INDEXER_CONN_STR", "ISSUE_INDEXER_HOST",
			"ISSUE_INDEXER_PROTOCOL", "ISSUE_INDEXER_USER", "ISSUE_INDEXER_PASSWD", "ISSUE_INDEXER_PASSWD_URI",
			"REPO_INDEXER_ENABLED", "REPO_INDEXER_TYPE", "REPO_INDEXER_CONN_STR"},
	}
	// ownedQueuePrefix covers the per-queue sections, which own the same
	// keys as [queue].
	ownedQueuePrefix = "queue."
)

// ownedKey reports why the operator owns section's key for this Gitea, or ""
// when spec.config may set it. section and key are normalized.
func ownedKey(gitea *hyperv1.Gitea, section, key string) string {
	switch {
	case slices.Contains(ownedSections, section) || strings.HasPrefix(section, ownedSectionPrefix):
		return fmt.Sprintf("the operator owns [%s]", section)
	case slices.Contains(ownedAnyKeys, key) ||
		slices.ContainsFunc(ownedAnyKeyPrefixes, func(p string) bool { return strings.HasPrefix(key, p) }):
		return fmt.Sprintf("the operator owns %s; use spec.objectStorage", key)
	case slices.Contains(ownedKeys[section], key),
		strings.HasPrefix(section, ownedQueuePrefix) && slices.Contains(ownedKeys["queue"], key):
		return fmt.Sprintf("the operator owns [%s] %s", section, key)
	case gitea.Spec.SMTP != nil && (section == "mailer" || section == "service" && key == "ENABLE_NOTIFY_MAIL"):
		return fmt.Sprintf("spec.smtp sets [%s] %s", section, key)
	case gitea.Spec.Prometheus && section == "metrics" && (key == "ENABLED" || key == "TOKEN"):
		// The ServiceMonitor scrapes without a token.
		return fmt.Sprintf("spec.prometheus sets [metrics] %s", key)
	}
	return ""
}

// anvil passes each setting to the forge as GITEA__SECTION__KEY, which the
// forge splits on "__" and in which it decodes _0X2E_-style escapes. So a
// section or key with a leading or trailing underscore, "__" or an escape
// would reach the forge as another name, perhaps one the operator owns, and
// _generals_ is the root section's name in the inline config. The patterns
// rule out the underscores, configEscapePattern the escapes.
var (
	configSectionPattern = regexp.MustCompile(`^[a-z0-9]+(_[a-z0-9]+)*([.-][a-z0-9]+(_[a-z0-9]+)*)*$`)
	configKeyPattern     = regexp.MustCompile(`^[A-Z0-9]+(_[A-Z0-9]+)*$`)
	configEscapePattern  = regexp.MustCompile(`(?i)_0x[0-9a-f]+_`)
)

// configSetting is one user setting being applied, and where it came from
// for error messages.
type configSetting struct {
	section, key, value, from string
}

// userSettings collects spec.config and spec.configFrom, normalized and
// checked. Errors the user has to fix wrap errUserInput.
func (r *GiteaReconciler) userSettings(ctx context.Context, gitea *hyperv1.Gitea) ([]configSetting, error) {
	var out []configSetting
	for _, c := range gitea.Spec.Config {
		for _, key := range slices.Sorted(maps.Keys(c.Settings)) {
			out = append(out, configSetting{
				section: strings.ToLower(c.Section), key: strings.ToUpper(key), value: c.Settings[key],
				from: fmt.Sprintf("spec.config[%s][%s]", c.Section, key),
			})
		}
	}
	for i := range gitea.Spec.ConfigFrom {
		src := &gitea.Spec.ConfigFrom[i]
		from := fmt.Sprintf("spec.configFrom[%s][%s]", src.Section, src.Key)
		v, err := r.secretValue(ctx, gitea.Namespace, &src.SecretKeyRef)
		var missing *secretMissingError
		if errors.As(err, &missing) && ptr.Deref(src.SecretKeyRef.Optional, false) {
			// An optional value that isn't there leaves the forge's default.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", from, err)
		}
		out = append(out, configSetting{
			section: strings.ToLower(src.Section), key: strings.ToUpper(src.Key), value: v, from: from,
		})
	}
	seen := map[[2]string]string{}
	for _, s := range out {
		if !configSectionPattern.MatchString(s.section) || configEscapePattern.MatchString(s.section) {
			return nil, fmt.Errorf("%w: %s: %q isn't an app.ini section name", errUserInput, s.from, s.section)
		}
		if !configKeyPattern.MatchString(s.key) || configEscapePattern.MatchString(s.key) {
			return nil, fmt.Errorf("%w: %s: %q isn't an app.ini key", errUserInput, s.from, s.key)
		}
		if why := ownedKey(gitea, s.section, s.key); why != "" {
			return nil, fmt.Errorf("%w: %s: %s", errUserInput, s.from, why)
		}
		if err := configValue(s.from, s.value); err != nil {
			return nil, err
		}
		id := [2]string{s.section, s.key}
		if prev, dup := seen[id]; dup {
			return nil, fmt.Errorf("%w: %s and %s set the same key", errUserInput, prev, s.from)
		}
		seen[id] = s.from
	}
	return out, nil
}

// indexerSvc renders the [indexer] section for spec.indexer. url is the
// search service's address, read from spec.indexer.url.
func indexerSvc(spec *hyperv1.IndexerSpec, url string) string {
	issues, code := "db", "off"
	if spec != nil {
		if spec.Issues != "" {
			issues = spec.Issues
		}
		if spec.Code != "" {
			code = spec.Code
		}
	}
	lines := []string{"ISSUE_INDEXER_TYPE=" + issues}
	if issues == "meilisearch" || issues == "elasticsearch" {
		lines = append(lines, "ISSUE_INDEXER_CONN_STR="+url)
	}
	if code == "off" {
		// The forge's default; leaving it out keeps the config, and so
		// the pod, of instances without spec.indexer as they were.
		return strings.Join(lines, "\n")
	}
	lines = append(lines, "REPO_INDEXER_ENABLED=true", "REPO_INDEXER_TYPE="+code)
	if code == "elasticsearch" {
		lines = append(lines, "REPO_INDEXER_CONN_STR="+url)
	}
	return strings.Join(lines, "\n")
}

// indexerConfig returns the [indexer] section, reading the search service's
// URL from its Secret when the backends need one.
func (r *GiteaReconciler) indexerConfig(ctx context.Context, gitea *hyperv1.Gitea) (string, error) {
	spec := gitea.Spec.Indexer
	var url string
	if spec != nil && spec.URL != nil {
		var err error
		if url, err = r.secretValue(ctx, gitea.Namespace, spec.URL); err != nil {
			return "", fmt.Errorf("spec.indexer.url: %w", err)
		}
		if err := configValue("spec.indexer.url", url); err != nil {
			return "", err
		}
	}
	return indexerSvc(spec, url), nil
}

// mergeSettings applies settings over the operator's sections, keyed by
// section as the inline-config Secret is. A setting replaces the operator's
// line for its key, or is appended to the section.
func mergeSettings(sections map[string]string, settings []configSetting) {
	for _, s := range settings {
		name := s.section
		if name == rootConfigSection {
			name = rootSection
		}
		var lines []string
		if existing := sections[name]; existing != "" {
			lines = strings.Split(existing, "\n")
		}
		replaced := false
		for i, line := range lines {
			k, _, _ := strings.Cut(line, "=")
			if strings.EqualFold(strings.TrimSpace(k), s.key) {
				lines[i] = s.key + "=" + s.value
				replaced = true
			}
		}
		if !replaced {
			lines = append(lines, s.key+"="+s.value)
		}
		sections[name] = strings.Join(lines, "\n")
	}
}

// userConfig adds spec.indexer and the user's settings to sections, and
// records the ConfigReady condition. It returns false, leaving sections
// alone, when the user has to fix something first; the caller then leaves
// the running pod as it is. Other errors are returned.
func (r *GiteaReconciler) userConfig(ctx context.Context, gitea *hyperv1.Gitea, sections map[string]string) (bool, error) {
	indexer, err := r.indexerConfig(ctx, gitea)
	var settings []configSetting
	if err == nil {
		settings, err = r.userSettings(ctx, gitea)
	}
	if errors.Is(err, errUserInput) {
		msg := err.Error()
		if !meta.IsStatusConditionPresentAndEqual(gitea.Status.Conditions, conditionConfigReady, metav1.ConditionFalse) {
			r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, reasonConfigInvalid, "Configure", "%s", msg)
		}
		markGitea(gitea, conditionConfigReady, metav1.ConditionFalse, reasonConfigInvalid, msg)
		markReady(gitea, false, reasonConfigInvalid, msg)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	sections["indexer"] = indexer
	mergeSettings(sections, settings)
	if gitea.Spec.Indexer == nil && len(gitea.Spec.Config) == 0 && len(gitea.Spec.ConfigFrom) == 0 {
		meta.RemoveStatusCondition(&gitea.Status.Conditions, conditionConfigReady)
		return true, nil
	}
	markGitea(gitea, conditionConfigReady, metav1.ConditionTrue, "Applied", appliedMessage(gitea.Spec.Indexer, len(settings)))
	return true, nil
}

// appliedMessage is ConfigReady's message once the config is applied.
func appliedMessage(spec *hyperv1.IndexerSpec, settings int) string {
	msg := fmt.Sprintf("%d setting(s) applied", settings)
	if spec == nil {
		return msg
	}
	issues, code := "db", "off"
	if spec.Issues != "" {
		issues = spec.Issues
	}
	if spec.Code != "" {
		code = spec.Code
	}
	return fmt.Sprintf("%s; issue search on %s, code search %s", msg, issues, code)
}

// heldUserConfig adds to sections the user's settings and [indexer] from
// the running pod's inline config, for while the current ones can't be
// applied. The operator's own sections are rendered fresh, so a rotated
// object storage key still reaches the pod. Settings the operator owns are
// taken from sections, not the old config; anything else in the old config
// was the user's, or an operator default with the value it still has. It
// returns false when there's no inline config yet.
func (r *GiteaReconciler) heldUserConfig(ctx context.Context, gitea *hyperv1.Gitea, sections map[string]string) (bool, error) {
	old := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-inline-config", Namespace: gitea.Namespace}, old)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var settings []configSetting
	for _, name := range slices.Sorted(maps.Keys(old.Data)) {
		body := string(old.Data[name])
		if name == "indexer" {
			sections[name] = body
			continue
		}
		section := name
		if section == rootSection {
			section = rootConfigSection
		}
		for line := range strings.SplitSeq(body, "\n") {
			k, v, found := strings.Cut(line, "=")
			k = strings.TrimSpace(k)
			if !found || k == "" || ownedKey(gitea, section, strings.ToUpper(k)) != "" {
				continue
			}
			settings = append(settings, configSetting{section: section, key: k, value: v})
		}
	}
	mergeSettings(sections, settings)
	return true, nil
}

package main

import (
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/cache"
)

// certManagerNamespace is where the operator looks up cert-manager's
// controller pods; it must be in the cache whenever the watch is restricted.
const certManagerNamespace = "cert-manager"

// cacheNamespaces turns a comma-separated namespace list into the manager
// cache's DefaultNamespaces. An empty list returns nil, which watches every
// namespace. A restricted list always includes the cert-manager namespace.
func cacheNamespaces(list string) map[string]cache.Config {
	var namespaces map[string]cache.Config
	for ns := range strings.SplitSeq(list, ",") {
		ns = strings.TrimSpace(ns)
		if ns == "" {
			continue
		}
		if namespaces == nil {
			namespaces = map[string]cache.Config{}
		}
		namespaces[ns] = cache.Config{}
	}
	if namespaces != nil {
		namespaces[certManagerNamespace] = cache.Config{}
	}
	return namespaces
}

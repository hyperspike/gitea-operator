/*
Copyright 2026.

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

package client

import "testing"

func TestNamePrefix(t *testing.T) {
	for _, tc := range []struct{ prefix, tag, alias string }{
		{"", "forge-operator/bucket", "alias/forge-operator/b-x"},
		{NamePrefix, "forge-operator/bucket", "alias/forge-operator/b-x"},
		{LegacyNamePrefix, "gitea-operator/bucket", "alias/gitea-operator/b-x"},
	} {
		if got := tagKey(tc.prefix, "bucket"); got != tc.tag {
			t.Errorf("tagKey(%q) = %q, want %q", tc.prefix, got, tc.tag)
		}
		if got := awsKeyAlias(tc.prefix, "b.x"); got != tc.alias {
			t.Errorf("awsKeyAlias(%q) = %q, want %q", tc.prefix, got, tc.alias)
		}
	}
}

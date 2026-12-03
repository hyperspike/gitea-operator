/*
Copyright 2026 Dan Molik.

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

package backup

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// CheckTables fails when the database has tables the dump would leave out.
// The forge's dump covers the tables of the model packages linked into the
// binary; anvil links them by hand, so a forge upgrade that adds a package
// would otherwise silently drop its tables from backups.
func CheckTables(dumped, present []string) error {
	known := map[string]bool{}
	for _, t := range dumped {
		known[strings.ToLower(t)] = true
	}
	var missing []string
	for _, t := range present {
		if !known[strings.ToLower(t)] {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("the database has tables anvil can't dump, so anvil needs updating for this forge version: %s",
			strings.Join(missing, ", "))
	}
	return nil
}

// SessionPath returns the directory of the file session provider, from the
// forge's session provider config, as the dump commands exclude it.
func SessionPath(provider, providerConfig string) string {
	if provider != "file" {
		return ""
	}
	var opts struct{ ProviderConfig string }
	if err := json.Unmarshal([]byte(providerConfig), &opts); err != nil {
		return ""
	}
	return opts.ProviderConfig
}

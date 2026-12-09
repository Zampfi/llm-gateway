package lib

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
)

// providersSeedOnlyEnv (Zamp fork): when "true", config.json providers only seed an empty config
// store. Once the store has any provider, the dashboard/API owns providers and the file's
// providers are ignored, so a deploy with a changed config.json never rewrites or deletes them.
const providersSeedOnlyEnv = "BIFROST_PROVIDERS_SEED_ONLY"

func providersSeedOnly() bool { return os.Getenv(providersSeedOnlyEnv) == "true" }

// checkKeyNamesUniqueAcrossProviders (Zamp fork): the config store matches a key without a stored
// ID by name across all providers, so keys that share a name collapse into one stored key and the
// others are lost without an error. Refuse such a config before it reaches the store.
func checkKeyNamesUniqueAcrossProviders(providers map[schemas.ModelProvider]configstore.ProviderConfig) error {
	owners := make(map[string][]string)
	for provider, cfg := range providers {
		for _, key := range cfg.Keys {
			if key.Name == "" { // unnamed keys are matched by ID only
				continue
			}
			owners[key.Name] = append(owners[key.Name], string(provider))
		}
	}
	var clashes []string
	for name, providerNames := range owners {
		if len(providerNames) > 1 {
			slices.Sort(providerNames)
			clashes = append(clashes, fmt.Sprintf("key name %q is used by %s", name, strings.Join(providerNames, ", ")))
		}
	}
	if len(clashes) == 0 {
		return nil
	}
	slices.Sort(clashes)
	return fmt.Errorf("provider key names must be unique across all providers, because the config store matches keys by name: %s",
		strings.Join(clashes, "; "))
}

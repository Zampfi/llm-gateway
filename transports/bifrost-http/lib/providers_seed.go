package lib

import "os"

// providersSeedOnlyEnv (Zamp fork): when "true", config.json providers only seed an empty config
// store. Once the store has any provider, the dashboard/API owns providers and the file's
// providers are ignored, so a deploy with a changed config.json never rewrites or deletes them.
const providersSeedOnlyEnv = "BIFROST_PROVIDERS_SEED_ONLY"

func providersSeedOnly() bool { return os.Getenv(providersSeedOnlyEnv) == "true" }

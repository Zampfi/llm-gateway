package lib

import (
	"context"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/stretchr/testify/require"
)

// Zamp fork: with BIFROST_PROVIDERS_SEED_ONLY=true, config.json providers seed an empty store
// once; after that the store (dashboard/API) owns providers and a changed file never rewrites them.
func TestLoadConfig_ProvidersSeedOnly(t *testing.T) {
	initTestLogger()
	t.Setenv(providersSeedOnlyEnv, "true")
	tempDir := createTempDir(t)
	ctx := context.Background()

	// Boot 1: the store is empty, so the file's provider is seeded.
	data := makeMinimalConfigData(tempDir)
	data.Providers = map[string]configstore.ProviderConfig{"openai": makeProviderConfig("seed-key", "sk-seed")}
	createConfigFile(t, tempDir, data)
	config, err := LoadConfig(ctx, tempDir)
	require.NoError(t, err)
	require.Contains(t, config.Providers, schemas.OpenAI)

	// A dashboard edit: a key added to the seeded provider.
	stored, err := config.ConfigStore.GetProvidersConfig(ctx)
	require.NoError(t, err)
	openai := stored[schemas.OpenAI]
	openai.Keys = append(openai.Keys, makeProviderConfig("ui-key", "sk-ui").Keys[0])
	stored[schemas.OpenAI] = openai
	require.NoError(t, config.ConfigStore.UpdateProvidersConfig(ctx, stored))
	config.Close(ctx)

	// Boot 2: the file changed the provider's settings and keys and added a provider.
	data.Providers = map[string]configstore.ProviderConfig{
		"openai":    makeProviderConfigWithNetwork("other-key", "sk-other", "https://changed.example"),
		"anthropic": makeProviderConfig("anthropic-key", "sk-ant"),
	}
	createConfigFile(t, tempDir, data)
	config, err = LoadConfig(ctx, tempDir)
	require.NoError(t, err)
	defer config.Close(ctx)

	stored, err = config.ConfigStore.GetProvidersConfig(ctx)
	require.NoError(t, err)
	for name, providers := range map[string]map[schemas.ModelProvider]configstore.ProviderConfig{
		"memory": config.Providers, "store": stored,
	} {
		require.NotContains(t, providers, schemas.Anthropic, "%s: file providers are ignored once the store has any", name)
		keyNames := []string{}
		for _, key := range providers[schemas.OpenAI].Keys {
			keyNames = append(keyNames, key.Name)
		}
		require.ElementsMatch(t, []string{"seed-key", "ui-key"}, keyNames, "%s: dashboard key kept, file keys ignored", name)
		nc := providers[schemas.OpenAI].NetworkConfig
		require.True(t, nc == nil || nc.BaseURL != "https://changed.example", "%s: file settings ignored", name)
	}
}

// Zamp fork: the store matches keys by name across all providers, so two providers whose keys
// share a name collapse into one stored key and the others' keys are lost without an error.
// Boot must refuse such a config instead.
func TestLoadConfig_RejectsKeyNamesSharedAcrossProviders(t *testing.T) {
	initTestLogger()
	tempDir := createTempDir(t)
	data := makeMinimalConfigData(tempDir)
	data.Providers = map[string]configstore.ProviderConfig{
		"openai":    makeProviderConfig("dev", "sk-openai"),
		"anthropic": makeProviderConfig("dev", "sk-ant"),
		"gemini":    makeProviderConfig("gemini-dev", "sk-gemini"),
	}
	createConfigFile(t, tempDir, data)

	_, err := LoadConfig(context.Background(), tempDir)

	require.Error(t, err)
	require.Contains(t, err.Error(), `key name "dev"`)
	require.Contains(t, err.Error(), "anthropic")
	require.Contains(t, err.Error(), "openai")
}

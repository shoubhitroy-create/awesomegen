package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/davidcollom/awesomegen/internal/config"
)

// TestSchemaIncludesEnumDefaults makes sure that enum types with custom
// JSONSchema methods still advertise their default values so editors suggest
// them.
func TestSchemaIncludesEnumDefaults(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config-schema.json"))
	require.NoError(t, err)

	var doc struct {
		Defs struct {
			List struct {
				Properties map[string]struct {
					Ref string `json:"$ref"`
				} `json:"properties"`
			} `json:"List"`
			StarsFormat struct {
				Default string `json:"default"`
			} `json:"StarsFormat"`
			TopicGroupingMode struct {
				Default string `json:"default"`
			} `json:"TopicGroupingMode"`
		} `json:"$defs"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))

	require.Equal(t, "#/$defs/StarsFormat", doc.Defs.List.Properties["stars_format"].Ref)
	require.Equal(t, string(config.StarsFormatLocale), doc.Defs.StarsFormat.Default)

	require.Equal(t, "#/$defs/TopicGroupingMode", doc.Defs.List.Properties["topic_grouping_mode"].Ref)
	require.Equal(t, string(config.TopicGroupingModeFlat), doc.Defs.TopicGroupingMode.Default)
}

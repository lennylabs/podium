package serverboot

import (
	"context"
	"fmt"
	"strings"

	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/store"
)

// declaredLayerIDErr refuses a registry configuration that declares a layer
// whose id breaks the §4.6 layer ID rule, the reserved ID included, before any
// store opens. The message names the declaration's position and states the
// rule, and writes the ID quoted so a control character in it cannot end the
// line.
//
// Spec: §4.6 (Layer IDs), §7.3.1 (Declared layers)
func (c *Config) declaredLayerIDErr() error {
	for i, entry := range c.declaredLayers {
		if entry.ID == "" {
			continue // layerConfigFromEntry names the missing id
		}
		if !layerid.Valid(entry.ID) {
			return fmt.Errorf("config.invalid: declared layer at position %d (id %s): %s", i+1, layerid.Quote(entry.ID), layerid.Rule)
		}
	}
	return nil
}

// logLayerID writes a layer ID for a log line: as it is when it meets the
// §4.6 rule, and quoted with every control and non-ASCII character escaped
// when it does not, so an ID an earlier release stored cannot forge a line.
func logLayerID(id string) string {
	if layerid.Valid(id) {
		return id
	}
	return layerid.Quote(id)
}

// warnInvalidLayerIDs logs one warning line for each live layer of tenantID
// whose ID breaks the §4.6 layer ID rule. A release before the rule stored
// such layers; the registry serves nothing from them and keeps them stored,
// so the line names the layer and the command that removes it. It repeats at
// each start until the layer is unregistered, records no audit event, and
// refuses nothing.
//
// Spec: §4.6 (Stored layers whose ID breaks the rule)
func warnInvalidLayerIDs(ctx context.Context, st store.Store, tenantID string, logf func(string, ...any)) error {
	layers, err := st.ListLayerConfigs(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("read the layers of tenant %s: %w", tenantID, err)
	}
	for _, l := range layers {
		if layerid.Valid(l.ID) {
			continue
		}
		logf("warning: layer %s has an ID that breaks the layer ID rule (%s); the registry serves nothing from it; a tenant admin removes it with `podium layer unregister %s`", layerid.Quote(l.ID), layerid.Rule, shellQuote(l.ID))
	}
	return nil
}

// shellQuote writes id as one POSIX shell word that a reader can paste into
// the suggested command. An ID of printable ASCII characters is single-quoted,
// and each single quote in it ends the quoted run, follows as an escaped
// quote, and starts a new run. Any other ID is written in the $'...' form that
// bash and zsh read, with every control, non-ASCII, backslash, and quote
// character escaped, so the warning line carries none of them raw.
func shellQuote(id string) string {
	printable := true
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] > 0x7e {
			printable = false
			break
		}
	}
	if printable {
		return "'" + strings.ReplaceAll(id, "'", `'\''`) + "'"
	}
	q := layerid.Quote(id)
	q = q[1 : len(q)-1]
	q = strings.ReplaceAll(q, `\"`, `"`)
	q = strings.ReplaceAll(q, "'", `\'`)
	return "$'" + q + "'"
}

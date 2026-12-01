package serverboot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// listFault fails the read of a tenant's layers.
type listFault struct{ store.Store }

func (listFault) ListLayerConfigs(context.Context, string) ([]store.LayerConfig, error) {
	return nil, errors.New("connection refused")
}

// TestWarnUndeclaredLayers_ReadFailure pins that a start that cannot read the
// tenant's layers fails with the tenant named and logs no warning.
//
// Spec: §7.3.1 (Declared layers)
func TestWarnUndeclaredLayers_ReadFailure(t *testing.T) {
	logs := 0
	err := warnUndeclaredLayers(context.Background(), listFault{Store: store.NewMemory()}, "default", &Config{}, func(string, ...any) { logs++ })
	if err == nil || !strings.Contains(err.Error(), "read the layers of tenant default: connection refused") || logs != 0 {
		t.Errorf("warnUndeclaredLayers = %v with %d log line(s)", err, logs)
	}
}

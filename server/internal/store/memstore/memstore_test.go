package memstore

import (
	"testing"

	"canarylab/internal/store"
	"canarylab/internal/store/storetest"
)

func TestContract(t *testing.T) {
	storetest.Run(t, func(*testing.T) store.Store { return New() })
}

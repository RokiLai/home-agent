package store

import (
	"reflect"
	"testing"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/device"
)

func TestControlPlaneCloneIsolatesAllMutableFields(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	load := 1.5
	source := NewControlPlaneSnapshot()
	source.Revision = 42
	source.Devices["dev"] = &device.Device{ID: "dev", Addresses: []string{"192.0.2.1"}, ControlProtocols: []int{1}, RuntimeFacts: &device.RuntimeFacts{Load1: &load}, HardwareIdentity: &device.HardwareFingerprint{Fingerprint: "original"}}
	source.Grants["grant"] = &device.DeviceGrant{UserID: "original"}
	source.ClaimTokens["token"] = &auth.ClaimToken{RemainingUses: 2}
	source.Bindings["binding"] = &DomainBinding{FQDN: "original", LastSyncedAt: &at}
	source.Tasks["task"] = &ReconcileTask{Attempts: 1}
	copy := source.Clone()
	if !reflect.DeepEqual(source, copy) {
		t.Fatal("clone changed snapshot values")
	}
	copy.Devices["dev"].ID = "changed"
	copy.Devices["dev"].Addresses[0] = "changed"
	copy.Devices["dev"].ControlProtocols[0] = 2
	*copy.Devices["dev"].RuntimeFacts.Load1 = 9
	copy.Devices["dev"].HardwareIdentity.Fingerprint = "changed"
	copy.Grants["grant"].UserID = "changed"
	copy.ClaimTokens["token"].RemainingUses = 0
	copy.Bindings["binding"].FQDN = "changed"
	*copy.Bindings["binding"].LastSyncedAt = time.Time{}
	copy.Tasks["task"].Attempts = 10
	if source.Devices["dev"].ID != "dev" || source.Devices["dev"].Addresses[0] != "192.0.2.1" || source.Devices["dev"].ControlProtocols[0] != 1 || *source.Devices["dev"].RuntimeFacts.Load1 != 1.5 || source.Devices["dev"].HardwareIdentity.Fingerprint != "original" || source.Grants["grant"].UserID != "original" || source.ClaimTokens["token"].RemainingUses != 2 || source.Bindings["binding"].FQDN != "original" || source.Bindings["binding"].LastSyncedAt.IsZero() || source.Tasks["task"].Attempts != 1 {
		t.Fatal("clone shares nested mutable data")
	}
	delete(copy.Devices, "dev")
	delete(copy.Grants, "grant")
	delete(copy.ClaimTokens, "token")
	delete(copy.Bindings, "binding")
	delete(copy.Tasks, "task")
	if len(source.Devices) != 1 || len(source.Grants) != 1 || len(source.ClaimTokens) != 1 || len(source.Bindings) != 1 || len(source.Tasks) != 1 {
		t.Fatal("clone shares maps")
	}
}

func TestControlPlaneClonePreservesNilAndEmpty(t *testing.T) {
	if (*ControlPlaneSnapshot)(nil).Clone() != nil {
		t.Fatal("nil snapshot changed")
	}
	for _, source := range []*ControlPlaneSnapshot{
		{}, NewControlPlaneSnapshot(),
		{Devices: map[string]*device.Device{"nil": nil, "empty": {Addresses: []string{}, ControlProtocols: []int{}}, "zero": {}}, Grants: map[string]*device.DeviceGrant{"nil": nil}, ClaimTokens: map[string]*auth.ClaimToken{"nil": nil}, Bindings: map[string]*DomainBinding{"nil": nil}, Tasks: map[string]*ReconcileTask{"nil": nil}},
	} {
		if !reflect.DeepEqual(source, source.Clone()) {
			t.Fatalf("nil/empty values changed: %+v", source)
		}
	}
}

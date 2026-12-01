package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"homeagent/internal/domainbinding"
	"homeagent/internal/store"
	"homeagent/internal/store/filestore"
)

func newDomainBindingAPIServer(t *testing.T) *Server {
	t.Helper()
	repository, err := filestore.OpenControlPlane(filepath.Join(t.TempDir(), "control-plane.json"))
	if err != nil {
		t.Fatal(err)
	}
	control := store.NewControlPlaneService(repository)
	return &Server{DomainBindings: domainbinding.NewService(control, nil), DomainBindingConfig: domainbinding.ConfigResult{State: domainbinding.ConfigUnconfigured}}
}

func TestServerDomainBindingPreflightIsReadOnlyAndCreateObservesExistingRecord(t *testing.T) {
	server := newDomainBindingAPIServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/domain-bindings/preflight", bytes.NewBufferString(`{"fqdn":"Srv.Rokilai.Online."}`))
	response := httptest.NewRecorder()
	server.preflightServerDomainBinding(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preflight status=%d body=%s", response.Code, response.Body.String())
	}
	var preflight map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &preflight); err != nil {
		t.Fatal(err)
	}
	if preflight["fqdn"] != "srv.rokilai.online" || preflight["writes_dns"] != false {
		t.Fatalf("preflight=%v", preflight)
	}
	bindings, err := server.DomainBindings.List(context.Background(), "", "")
	if err != nil || len(bindings) != 0 {
		t.Fatalf("preflight persisted bindings=%v err=%v", bindings, err)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/v1/server/domain-bindings", bytes.NewBufferString(`{"fqdn":"srv.rokilai.online","expected_revision":0,"existing_record":true}`))
	response = httptest.NewRecorder()
	server.createServerDomainBinding(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	var binding domainbinding.Binding
	if err := json.Unmarshal(response.Body.Bytes(), &binding); err != nil {
		t.Fatal(err)
	}
	if binding.ConfigState != domainbinding.ConfigObserving || binding.RuntimeState != domainbinding.RuntimeWaitingReport {
		t.Fatalf("binding=%+v", binding)
	}
}

func TestCreateServerDomainBindingRejectsDuplicateFQDNAndIgnoresStaleRevision(t *testing.T) {
	server := newDomainBindingAPIServer(t)
	if _, err := server.DomainBindings.Create(context.Background(), domainbinding.CreateCommand{
		SourceType:       domainbinding.SourceServer,
		SourceID:         domainbinding.LocalServerSourceID,
		FQDN:             "first.rokilai.online",
		ExpectedRevision: 0,
		ExistingRecord:   true,
	}); err != nil {
		t.Fatal(err)
	}

	// Stale revision for a different FQDN should succeed
	reqDiff := httptest.NewRequest(http.MethodPost, "/api/v1/server/domain-bindings", bytes.NewBufferString(`{"fqdn":"second.rokilai.online","expected_revision":0,"existing_record":true}`))
	respDiff := httptest.NewRecorder()
	server.createServerDomainBinding(respDiff, reqDiff)
	if respDiff.Code != http.StatusCreated {
		t.Fatalf("create second status=%d body=%s", respDiff.Code, respDiff.Body.String())
	}

	// Duplicate FQDN returns 409 conflict
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/domain-bindings", bytes.NewBufferString(`{"fqdn":"first.rokilai.online","expected_revision":999,"existing_record":true}`))
	response := httptest.NewRecorder()
	server.createServerDomainBinding(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("duplicate create status=%d body=%s", response.Code, response.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "conflict" || body["code"] != "fqdn_already_exists" {
		t.Fatalf("duplicate create body=%v", body)
	}
	bindings, err := server.DomainBindings.List(context.Background(), domainbinding.SourceServer, domainbinding.LocalServerSourceID)
	if err != nil || len(bindings) != 2 {
		t.Fatalf("bindings=%+v err=%v", bindings, err)
	}
}

func TestScopedDomainBindingTransitionsRejectIDORAndPreserveDNSContract(t *testing.T) {
	server := newDomainBindingAPIServer(t)
	binding, err := server.DomainBindings.Create(context.Background(), domainbinding.CreateCommand{SourceType: domainbinding.SourceDevice, SourceID: "device-1", FQDN: "device.rokilai.online", ExpectedRevision: 0, ExistingRecord: true})
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/v1/devices/device-2/domain-bindings/x/enable", bytes.NewBufferString(`{"expected_revision":1,"publisher_disabled_confirmed":true}`))
	request.SetPathValue("id", "device-2")
	request.SetPathValue("binding_id", binding.BindingID)
	response := httptest.NewRecorder()
	server.enableDeviceDomainBinding(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("cross-device enable status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "/api/v1/devices/device-1/domain-bindings/x/enable", bytes.NewBufferString(`{"expected_revision":1,"publisher_disabled_confirmed":false}`))
	request.SetPathValue("id", "device-1")
	request.SetPathValue("binding_id", binding.BindingID)
	response = httptest.NewRecorder()
	server.enableDeviceDomainBinding(response, request)
	if response.Code != http.StatusPreconditionFailed {
		t.Fatalf("unconfirmed enable status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "/api/v1/devices/device-1/domain-bindings/x/enable", bytes.NewBufferString(`{"expected_revision":1,"publisher_disabled_confirmed":true}`))
	request.SetPathValue("id", "device-1")
	request.SetPathValue("binding_id", binding.BindingID)
	response = httptest.NewRecorder()
	server.enableDeviceDomainBinding(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("enable status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "/api/v1/devices/device-1/domain-bindings/x/disable", bytes.NewBufferString(`{"expected_revision":2}`))
	request.SetPathValue("id", "device-1")
	request.SetPathValue("binding_id", binding.BindingID)
	response = httptest.NewRecorder()
	server.disableDeviceDomainBinding(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("disable status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodDelete, "/api/v1/devices/device-1/domain-bindings/x", bytes.NewBufferString(`{"expected_revision":3}`))
	request.SetPathValue("id", "device-1")
	request.SetPathValue("binding_id", binding.BindingID)
	response = httptest.NewRecorder()
	server.deleteDeviceDomainBinding(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", response.Code, response.Body.String())
	}
	bindings, err := server.DomainBindings.List(context.Background(), domainbinding.SourceDevice, "device-1")
	if err != nil || len(bindings) != 0 {
		t.Fatalf("deleted bindings=%+v err=%v", bindings, err)
	}
}

func TestDomainBindingHandlersRejectInvalidRequestsAndUnavailableService(t *testing.T) {
	server := &Server{}
	response := httptest.NewRecorder()
	server.listServerDomainBindings(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable status=%d", response.Code)
	}

	server = newDomainBindingAPIServer(t)
	response = httptest.NewRecorder()
	server.preflightServerDomainBinding(response, httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"fqdn":"fake-rokilai.online"}`)))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid fqdn status=%d", response.Code)
	}
	response = httptest.NewRecorder()
	server.createServerDomainBinding(response, httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"unknown":true}`)))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status=%d", response.Code)
	}
}

func TestDomainBindingAPIListsReturnFQDNOrder(t *testing.T) {
	repository, err := filestore.OpenControlPlane(filepath.Join(t.TempDir(), "control-plane.json"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := store.NewControlPlaneSnapshot()
	for _, source := range []string{"server", "device"} {
		for _, name := range []string{"z", "a", "b", "deleted"} {
			id := source + "-" + name
			state := "observing"
			if name == "deleted" {
				state = "deleted"
			}
			sourceID := domainbinding.LocalServerSourceID
			if source == "device" {
				sourceID = "device-1"
			}
			snapshot.Bindings[id] = &store.DomainBinding{BindingID: id, FQDN: name + "-" + source + ".rokilai.online", SourceType: source, SourceID: sourceID, ConfigState: state, Revision: 1}
		}
	}
	committed, err := repository.Commit(context.Background(), 0, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{DomainBindings: domainbinding.NewService(store.NewControlPlaneService(repository), nil)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/server/domain-bindings", server.listServerDomainBindings)
	mux.HandleFunc("GET /api/v1/devices/{id}/domain-bindings", server.listDeviceDomainBindings)
	transport := httptest.NewServer(mux)
	defer transport.Close()
	for attempt := 0; attempt < 10; attempt++ {
		for _, source := range []string{"server", "device"} {
			path := "/api/v1/server/domain-bindings"
			if source == "device" {
				path = "/api/v1/devices/device-1/domain-bindings"
			}
			response, err := http.Get(transport.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Bindings []domainbinding.Binding `json:"bindings"`
				Revision uint64                  `json:"revision"`
			}
			err = json.NewDecoder(response.Body).Decode(&result)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusOK || len(result.Bindings) != 3 || result.Revision != committed.Revision {
				t.Fatalf("status=%d result=%+v", response.StatusCode, result)
			}
			for i, name := range []string{"a", "b", "z"} {
				binding := result.Bindings[i]
				if binding.FQDN != name+"-"+source+".rokilai.online" || string(binding.SourceType) != source || binding.ConfigState == domainbinding.ConfigDeleted {
					t.Fatalf("bindings[%d]=%+v", i, binding)
				}
			}
		}
	}
	before, err := repository.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if before.Revision != committed.Revision || len(before.Bindings) != 8 {
		t.Fatal("API list modified persistence")
	}
}

func TestServerCNAMEBindingPreflightCreateAndValidation(t *testing.T) {
	server := newDomainBindingAPIServer(t)

	// Valid CNAME preflight
	req := httptest.NewRequest(http.MethodPost, "/api/v1/server/domain-bindings/preflight", bytes.NewBufferString(`{"fqdn":"vibeone.rokilai.online","record_type":"CNAME","target_fqdn":"rokilai.online"}`))
	resp := httptest.NewRecorder()
	server.preflightServerDomainBinding(resp, req)
	var preflight map[string]any
	if err := json.Unmarshal(resp.Body.Bytes(), &preflight); err != nil {
		t.Fatal(err)
	}
	if resp.Code != http.StatusOK || preflight["available"] != true || preflight["record_type"] != "CNAME" || preflight["target_fqdn"] != "rokilai.online" {
		t.Fatalf("status=%d preflight=%+v", resp.Code, preflight)
	}

	// Create CNAME with proxied=true
	req = httptest.NewRequest(http.MethodPost, "/api/v1/server/domain-bindings", bytes.NewBufferString(`{"fqdn":"car.rokilai.online","record_type":"CNAME","target_fqdn":"rokilai.online","proxied":true,"expected_revision":0}`))
	resp = httptest.NewRecorder()
	server.createServerDomainBinding(resp, req)
	var created domainbinding.Binding
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if resp.Code != http.StatusCreated || created.RecordType != domainbinding.RecordTypeCNAME || created.TargetFQDN != "rokilai.online" || !created.Proxied || created.RuntimeState != domainbinding.RuntimePending {
		t.Fatalf("status=%d created=%+v", resp.Code, created)
	}

	// Invalid CNAME (zone apex) returns 400
	req = httptest.NewRequest(http.MethodPost, "/api/v1/server/domain-bindings/preflight", bytes.NewBufferString(`{"fqdn":"rokilai.online","record_type":"CNAME","target_fqdn":"target.rokilai.online"}`))
	resp = httptest.NewRecorder()
	server.preflightServerDomainBinding(resp, req)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("apex CNAME status=%d, want 400", resp.Code)
	}

	// Invalid record_type returns 400
	req = httptest.NewRequest(http.MethodPost, "/api/v1/server/domain-bindings/preflight", bytes.NewBufferString(`{"fqdn":"bad.rokilai.online","record_type":"MX"}`))
	resp = httptest.NewRecorder()
	server.preflightServerDomainBinding(resp, req)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("invalid record_type status=%d, want 400", resp.Code)
	}
}

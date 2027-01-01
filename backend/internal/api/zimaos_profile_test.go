package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/go-chi/chi/v5"
	"webkvm/internal/compute"
	"webkvm/internal/models"
)

func TestZimaOSIndex(t *testing.T) {
	for _, flag := range []string{"", "0", "1"} {
		t.Setenv("WEBKVM_ZIMAOS", flag)
		rec := httptest.NewRecorder()
		serveIndex(fstest.MapFS{"index.html": {Data: []byte(`<html lang="en">`)}}, rec, httptest.NewRequest("GET", "/", nil))
		if strings.Contains(rec.Body.String(), `data-zimaos="1"`) != (flag == "1") {
			t.Fatal(flag, rec.Body.String())
		}
	}
}

type profileBackend struct {
	mockGuestCompute
	network models.Network
	created models.CreateNetworkRequest
}

func (b *profileBackend) ListNetworks() ([]models.Network, error) {
	return []models.Network{b.network}, nil
}
func (b *profileBackend) CreateNetwork(req models.CreateNetworkRequest) (models.Network, error) {
	b.created = req
	return models.Network{}, nil
}
func (b *profileBackend) DeleteIncusImage(string) error { return compute.ErrImageNotFound }
func (b *profileBackend) FSFreezeStatus(string) (string, error) {
	return "", compute.ErrAgentUnreachable
}

func TestZimaOSVerifyNetwork(t *testing.T) {
	t.Setenv("WEBKVM_ZIMAOS", "1")
	b := &profileBackend{}
	h := &Handler{compute: b}
	if err := h.ensureVerifyNetwork(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b.created.Backend != "libvirt" || b.created.Kind != "isolated" || b.created.CIDR != "" || b.created.DHCP == nil || *b.created.DHCP {
		t.Fatalf("%+v", b.created)
	}
	b.network = models.Network{Name: verifyNetworkName, Active: true, Backend: "libvirt", Kind: "isolated", Forward: "isolated"}
	if err := h.ensureVerifyNetwork(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.network.External = true
	if err := h.ensureVerifyNetwork(context.Background()); err == nil {
		t.Fatal("reused an external network")
	}
}

func TestDeploymentValidation(t *testing.T) {
	b := &profileBackend{}
	b.vm.State = models.VMStateRunning
	h := &Handler{compute: b}
	r := chi.NewRouter()
	r.Post("/pools", h.CreatePool)
	r.Post("/volumes", h.CreateVolume)
	r.Post("/probe", h.ProbePVE)
	r.Post("/pull", h.PullContainerImage)
	r.Delete("/images/{fingerprint}", h.DeleteContainerImage)
	r.Delete("/nets/{id}/{mac}", h.ReleaseNetworkLease)
	r.Post("/bus/{id}/{dev}", h.ChangeDiskBus)
	r.Get("/freeze/{id}", h.VMGuestFSFreezeStatus)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/pools", `{"name":"test","type":"bogus"}`, 400},
		{"POST", "/volumes", `{"name":"../disk","capacity":1}`, 400},
		{"POST", "/probe", `{"host":"example.org"}`, 400},
		{"POST", "/pull", `{"ref":"bogus::ref"}`, 400},
		{"DELETE", "/images/missing", "", 404},
		{"DELETE", "/nets/net/bad?ip=192.0.2.1", "", 400},
		{"POST", "/bus/vm/vda", `{"bus":"sata"}`, 409},
		{"GET", "/freeze/vm", "", http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != tc.status || (tc.path == "/freeze/vm" && !strings.Contains(rec.Body.String(), `"available":false`)) {
			t.Errorf("%s: %d %s", tc.path, rec.Code, rec.Body)
		}
	}
}

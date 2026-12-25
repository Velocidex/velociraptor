package authenticators

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
)

func TestIpFilterRemoteAddress(t *testing.T) {
	handler := IpFilter(&config_proto.Config{GUI: &config_proto.GUIConfig{
		AllowedCidr: []string{"192.0.2.0/24", "2001:db8::/32", "fe80::/10"},
	}}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	for address, expected := range map[string]int{
		"192.0.2.1:4312":      http.StatusOK,
		"198.51.100.1:4312":   http.StatusUnauthorized,
		"[2001:db8::5]:4312":  http.StatusOK,
		"[2001:db9::5]:4312":  http.StatusUnauthorized,
		"[fe80::1%eth0]:4312": http.StatusOK,
		"not an address":      http.StatusUnauthorized,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = address
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		assert.Equal(t, expected, w.Code, address)
	}
}

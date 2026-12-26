package instance

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

const (
	Header = "X-Served-By"
	Path   = "/instance"
)

type Identity struct {
	Service   string    `json:"service"`
	Instance  string    `json:"instance"`
	Address   string    `json:"address"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"startedAt"`
}

func (i Identity) String() string {
	return fmt.Sprintf("service=%s; instance=%s; address=%s; version=%s", i.Service, i.Instance, i.Address, i.Version)
}

func Address(listening string) string {
	host, port, err := net.SplitHostPort(listening)
	if err != nil {
		return listening
	}
	if ip := net.ParseIP(host); ip != nil && !ip.IsUnspecified() {
		return listening
	}
	return net.JoinHostPort(firstAddress(), port)
}

func firstAddress() string {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return "unknown"
	}
	for _, address := range addresses {
		if network, ok := address.(*net.IPNet); ok && !network.IP.IsLoopback() && network.IP.To4() != nil {
			return network.IP.String()
		}
	}
	return "unknown"
}

func Wrap(next http.Handler, address string, getenv func(string) string) http.Handler {
	hostname, err := os.Hostname()
	if err != nil {
		hostname = "unknown"
	}
	identity := Identity{
		Service:   orUnknown(getenv("SERVICE_NAME")),
		Instance:  hostname,
		Address:   address,
		Version:   orUnknown(getenv("APP_VERSION")),
		StartedAt: time.Now().UTC(),
	}
	expose := getenv("EXPOSE_INSTANCE_HEADERS") == "true"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == Path && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(identity)
			return
		}
		if expose {
			w.Header().Add(Header, identity.String())
		}
		next.ServeHTTP(w, r)
	})
}

func orUnknown(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}

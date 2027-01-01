package api

// First-run and demo support for the UI:
//
//	GET  /api/v1/setup        where the receivers listen, whether this is demo data
//	POST /api/v1/demo/clear   demo databases only: stop and delete the demo
//
// The welcome panel shows the connect commands for this server's actual
// addresses; the demo ribbon needs to know the data is synthetic.

import "net/http"

// Setup describes how agents reach this server. It holds addresses only,
// never tokens.
type Setup struct {
	// Demo is true when the database holds swarmwatch demo data.
	Demo bool `json:"demo"`
	// OTLPGRPC and OTLPHTTP are the receivers' listen addresses (host:port;
	// empty when that receiver is off).
	OTLPGRPC string `json:"otlp_grpc,omitempty"`
	OTLPHTTP string `json:"otlp_http,omitempty"`
	// OTLPGRPCURL and OTLPHTTPURL are the endpoints senders should use,
	// with scheme (https when the receiver serves TLS): the advertised URL
	// when the operator set one (-otlp-advertise-grpc/-http), otherwise
	// built from the listen address.
	OTLPGRPCURL string `json:"otlp_grpc_url,omitempty"`
	OTLPHTTPURL string `json:"otlp_http_url,omitempty"`
	// Reach says what the URLs mean: "loopback" (bound to loopback: they
	// work on the server's machine), "advertised" (set by the operator for
	// senders), or "unspecified" (bound to every interface and not
	// advertised: the URL names the server's own host, and senders
	// elsewhere need the name, port-forward or proxy that reaches it).
	Reach string `json:"reach,omitempty"`
	// IngestToken is true when OTLP ingest needs a bearer token (the
	// connect commands then need OTEL_EXPORTER_OTLP_HEADERS too).
	IngestToken bool `json:"ingest_token"`
}

func (s *Server) registerSetup(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/setup", func(w http.ResponseWriter, _ *http.Request) {
		out := Setup{}
		if s.Setup != nil {
			out = *s.Setup
		}
		writeJSON(w, out)
	})
	if s.ClearDemo == nil {
		return
	}
	mux.HandleFunc("POST /api/v1/demo/clear", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status": "stopping; the demo data is deleted once the server has stopped"}` + "\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		go s.ClearDemo()
	})
}

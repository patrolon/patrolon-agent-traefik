// Command faketraefik serves a made up Traefik API and metrics for development
// and demos. It is not built into the image.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/patrolon/patrolon-agent-traefik/src/internal/traefik/traefiktest"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8099", "address to listen on")
	flag.Parse()
	server := &http.Server{Addr: *listen, Handler: traefiktest.New(), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("fake Traefik on http://%s (API under /api, metrics on /metrics)", *listen)
	log.Fatal(server.ListenAndServe())
}

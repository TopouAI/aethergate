// Command mockllm runs the imitation inference service. See package mock.
package main

import (
	"flag"
	"log"
	"net/http"

	"github.com/topoai/aethergate/tools/mockllm/mock"
)

func main() {
	address := flag.String("addr", "127.0.0.1:18000", "listen address")
	flag.Parse()
	log.Printf("mock model service on %s", *address)
	log.Fatal(http.ListenAndServe(*address, mock.Handler()))
}

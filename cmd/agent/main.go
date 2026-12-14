package main

import (
	"log"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/advanced"
)

func main() {
	if err := advanced.Serve(); err != nil {
		log.Fatal(err)
	}
}

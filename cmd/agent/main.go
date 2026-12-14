package main

import (
	"log"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/advanced"
)

var (
	serve = advanced.Serve
	fatal = log.Fatal
)

func main() {
	if err := serve(); err != nil {
		fatal(err)
	}
}

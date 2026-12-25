// healthcheck exits 0 when the URL answers 200; distroless images have no curl.
package main

import (
	"net/http"
	"os"
	"time"
)

func main() {
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(os.Args[1])
	if err != nil || resp.StatusCode != http.StatusOK {
		os.Exit(1)
	}
}

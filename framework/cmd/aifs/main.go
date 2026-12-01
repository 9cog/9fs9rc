// Command aifs serves the 9cog AI filesystem over 9P2000.
//
//	aichat --serve                 # LLM backend on 127.0.0.1:8000
//	aifs -listen 127.0.0.1:5641    # this server
//	mount -t 9p -o trans=tcp,port=5641,version=9p2000,uname=$USER 127.0.0.1 /ai
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/9cog/9fs9rc/framework/aifs"
)

func main() {
	cfg := aifs.DefaultConfig()
	// Loopback by default: 9P attach names are not authenticated.
	cfg.ListenAddr = "127.0.0.1:5641"
	configPath := flag.String("config", "", "JSON config file (flags override it)")
	listen := flag.String("listen", "", "listen address (default "+cfg.ListenAddr+")")
	backend := flag.String("backend", "", "OpenAI-compatible backend base URL (default "+cfg.Backend.BaseURL+")")
	model := flag.String("model", "", "model for new sessions (default "+cfg.DefaultModel+")")
	embedModel := flag.String("embed-model", "", "model for embed and rag (default: the backend's first embedding model)")
	state := flag.String("state", "", "file to persist sessions and the knowledge graph in (default: none, state is lost on exit)")
	dumpTopology := flag.Bool("dump-topology", false, "print the topology as JSON (the format 120c reads) and exit")
	debug := flag.Int("debug", 0, "go9p debug level")
	flag.Parse()

	if *configPath != "" {
		data, err := os.ReadFile(*configPath)
		if err != nil {
			log.Fatal(err)
		}
		if err := json.Unmarshal(data, cfg); err != nil {
			log.Fatalf("%s: %v", *configPath, err)
		}
	}
	if *listen != "" {
		cfg.ListenAddr = *listen
	}
	if *backend != "" {
		cfg.Backend.BaseURL = *backend
	}
	if *model != "" {
		cfg.DefaultModel = *model
	}
	if *embedModel != "" {
		cfg.EmbedModel = *embedModel
	}
	if *state != "" {
		cfg.StateFile = *state
	}

	srv := aifs.NewServer(cfg)
	if *dumpTopology {
		if err := srv.LoadState(); err != nil {
			log.Fatalf("loading state: %v", err)
		}
		fmt.Print(srv.TopologyJSON())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := srv.SyncModels(ctx); err != nil {
		log.Printf("could not list models from %s (%v); using built-in list", cfg.Backend.BaseURL, err)
	}
	cancel()
	// A state file that cannot be read stops the server rather than being
	// overwritten with an empty state on the next change.
	if err := srv.LoadState(); err != nil {
		log.Fatalf("loading state: %v", err)
	}

	ninep := aifs.NewNineP(srv)
	ninep.Debuglevel = *debug
	log.Printf("aifs: serving /ai on %s, backend %s", cfg.ListenAddr, cfg.Backend.BaseURL)
	log.Fatal(ninep.ListenAndServe("tcp", cfg.ListenAddr))
}

// ludlite: a light, agent-first data explorer for PostgreSQL.
// One binary exposes an MCP server (stdio or HTTP) and a dashboard web page.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const usage = `ludlite %s — explorateur PostgreSQL pensé pour les agents

Usage :
  ludlite serve [options]   MCP sur /mcp (HTTP) + dashboards web
  ludlite mcp   [options]   MCP sur stdio (Claude Desktop / Code)
  ludlite init  [--dir D]   crée le dossier projet (notes/, dashboards/)

Options :
`

func main() {
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		os.Args = []string{os.Args[0], "help", "-h"}
	}
	cmd := os.Args[1]
	fl := flag.NewFlagSet(cmd, flag.ExitOnError)
	dbURL := fl.String("db", "", "URL PostgreSQL (défaut : $DATABASE_URL)")
	dir := fl.String("dir", "", "dossier projet (défaut : $LUDLITE_DIR, sinon .)")
	addr := fl.String("addr", "", "adresse d'écoute, serve (défaut : $LUDLITE_ADDR, sinon 127.0.0.1:8080)")
	public := fl.String("url", "", "URL publique de l'interface (défaut : $LUDLITE_URL, sinon http://<addr>)")
	token := fl.String("token", "", "jeton exigé sur /mcp et /api, serve (défaut : $LUDLITE_TOKEN)")
	timeout := fl.Duration("timeout", 30*time.Second, "délai maximal par requête")
	fl.Usage = func() { fmt.Fprintf(os.Stderr, usage, version); fl.PrintDefaults() }
	fl.Parse(os.Args[2:])
	// Environment is read after parsing so that --help never prints secrets.
	*dbURL = firstNonEmpty(*dbURL, os.Getenv("DATABASE_URL"))
	*dir = firstNonEmpty(*dir, os.Getenv("LUDLITE_DIR"), ".")
	*addr = firstNonEmpty(*addr, os.Getenv("LUDLITE_ADDR"), "127.0.0.1:8080")
	*public = firstNonEmpty(*public, os.Getenv("LUDLITE_URL"))
	*token = firstNonEmpty(*token, os.Getenv("LUDLITE_TOKEN"))

	proj := &Project{dir: *dir}
	if cmd == "init" {
		if err := proj.Init(); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("projet prêt dans %s (notes/index.md, dashboards/)\n", *dir)
		return
	}
	if cmd != "serve" && cmd != "mcp" {
		fl.Usage()
		os.Exit(2)
	}
	if *dbURL == "" {
		log.Fatal("--db ou $DATABASE_URL requis")
	}
	if err := proj.Init(); err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := OpenDB(ctx, *dbURL, *timeout)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	base := *public
	if base == "" {
		base = "http://" + *addr
	}
	app := &App{db: db, proj: proj, baseURL: strings.TrimRight(base, "/")}

	if cmd == "mcp" {
		log.SetOutput(os.Stderr)
		if err := app.NewMCPServer().Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
			log.Fatal(err)
		}
		return
	}

	srv := &http.Server{Addr: *addr, Handler: app.Handler(*token), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sh)
	}()
	log.Printf("ludlite %s : interface %s , MCP %s/mcp , projet %s", version, app.baseURL, app.baseURL, *dir)
	if *token == "" && !strings.HasPrefix(*addr, "127.0.0.1") && !strings.HasPrefix(*addr, "localhost") {
		log.Printf("attention : écoute sur %s sans --token", *addr)
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

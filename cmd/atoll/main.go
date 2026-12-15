// Command atoll runs a loopback-only single-template controller.
package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/atoll"
	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
	"github.com/luminyra/isle/opensandbox"
	"github.com/luminyra/tick"
	"github.com/luminyra/ward/authz"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := cask.Open("pgx", cask.PoolConfig{URL: os.Getenv("ATOLL_DATABASE_URL")}, cask.Config{Dialect: cask.Postgres})
	if err != nil {
		log.Fatal("database unavailable")
	}
	defer db.Close()
	var p isle.Provider
	switch os.Getenv("ATOLL_PROVIDER") {
	case "fly":
		p, err = isle.NewFly("https://api.machines.dev", os.Getenv("ATOLL_FLY_APP"), os.Getenv("ATOLL_PROVIDER_KEY"))
	case "opensandbox":
		p, err = opensandbox.New(os.Getenv("ATOLL_ORIGIN"), os.Getenv("ATOLL_PROVIDER_KEY"))
	default:
		log.Fatal("unknown provider")
	}
	if err != nil {
		log.Fatal(err)
	}
	if len(os.Args) > 1 {
		reviewer, err := atoll.OpenReviewer(ctx, db, p, os.Getenv("ATOLL_BACKEND_ID"))
		if err != nil {
			log.Fatal("cannot open reviewer for this backend")
		}
		switch {
		case len(os.Args) == 2 && os.Args[1] == "review":
			list, err := reviewer.Review(ctx)
			if err != nil {
				log.Fatal("review query failed")
			}
			if err = json.NewEncoder(os.Stdout).Encode(list); err != nil {
				log.Fatal(err)
			}
		case len(os.Args) == 5 && os.Args[1] == "resolve-absent":
			checks, err := strconv.Atoi(os.Args[3])
			if err != nil {
				log.Fatal("invalid check count")
			}
			var operator string
			if err = db.Pool().QueryRowContext(ctx, "SELECT session_user").Scan(&operator); err != nil {
				log.Fatal("cannot identify operator")
			}
			if err = reviewer.ResolveAbsent(ctx, os.Args[2], checks, operator, os.Args[4]); err != nil {
				log.Fatal(err)
			}
		default:
			log.Fatal("usage: atoll review | resolve-absent LEASE CHECKS EVIDENCE_REF")
		}
		return
	}
	ward, err := authz.NewClient(os.Getenv("ATOLL_WARD_ORIGIN"))
	if err != nil {
		log.Fatal(err)
	}
	s, err := atoll.New(ctx, db, atoll.Config{BackendID: os.Getenv("ATOLL_BACKEND_ID"), Template: isle.Spec{Template: os.Getenv("ATOLL_TEMPLATE"), Image: os.Getenv("ATOLL_IMAGE"), CPU: 1, MemoryMiB: 256}, Limit: 1, TTL: 15 * time.Minute, Ward: ward, Provider: p})
	if err != nil {
		if err == atoll.ErrBackend {
			log.Fatal(err)
		}
		log.Fatal("configuration or migration failed")
	}
	var scheduler tick.Scheduler
	scheduler.Add(s.Job(2 * time.Second))
	srv := http.Server{Addr: "127.0.0.1:9148", Handler: s.Handler(), ReadTimeout: 10 * time.Second, WriteTimeout: 60 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Print(err)
			stop()
		}
	}()
	if err := scheduler.Run(ctx); err != nil && ctx.Err() == nil {
		log.Print(err)
	}
	end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.Shutdown(end)
}

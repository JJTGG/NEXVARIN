package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func run() error {
	if len(os.Args) == 2 && os.Args[1] == "host-connector" {
		return runHostConnector()
	}
	if len(os.Args) == 2 && os.Args[1] == "hash-password" {
		data, err := io.ReadAll(io.LimitReader(bufio.NewReader(os.Stdin), passwordMax+3))
		if err != nil || len(data) > passwordMax+2 {
			return errors.New("invalid password input")
		}
		password := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		if strings.ContainsAny(password, "\r\n") {
			return errors.New("password must be one line")
		}
		hash, err := makePasswordHash(password)
		if err != nil {
			return err
		}
		fmt.Println(hash)
		return nil
	}
	if len(os.Args) != 1 {
		return errors.New("unknown command")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	app := newApp(cfg)
	server := &http.Server{
		Addr: cfg.listen, Handler: app, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 * 1024,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result := make(chan error, 1)
	go func() { result <- server.ListenAndServe() }()
	log.Printf("Console development listener: %s (loopback only; not production)", cfg.origin)
	select {
	case err = <-result:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		return nil
	}
}
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

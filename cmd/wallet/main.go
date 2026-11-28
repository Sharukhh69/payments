package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request){
		logger.Info("health check", "remote", r.RemoteAddr)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`+"\n"))
	})

	//creating and using our own http server
	srv := &http.Server{
		Addr: ":8081",
		Handler: mux,
		//preventing slow-lorris attack (sending headers byte by byte)
		ReadHeaderTimeout: 5 * time.Second,
	}

	//implementing a graceful shutdown:
	//creating a context(carries cancelation n deadlines) and its stop function
	ctx, stop := signal.NotifyContext(
		context.Background(),
		 os.Interrupt,//ctrl+c
		  syscall.SIGTERM, // sigterm is the external tools/software sending a warning signal before terminating 
		)
	
	//stop the monitoring once the func finishes
	defer stop()


	go func(){
		logger.Info("wallet service listening", "addr", srv.Addr)
		//checking whether we got the error due to a normal server close or not
		//if not then immediately terminate the application 
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed){
			logger.Error("server failed", "err", err)
			os.Exit(1)
		}

	}()

	//waiting till the cancellation happens
	<-ctx.Done()

	logger.Info("shutting down gracefully")

	//creating a timeout ctx for the shutdown so the shutdown doesnt take longer than 10 secs
	shutdownCtx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)

	defer cancel()

	//read the docs of shutdown method!!
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("shutdown failed", "err", err)
	}

	logger.Info("server stopped")


}
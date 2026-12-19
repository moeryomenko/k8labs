// Command cpu-limits-observer serves read-only, unqualified cgroup observations.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuobserver"
)

type observerOptions struct {
	root, namespace, node, runID, inventory, listen string
	allowPodNetwork                                 bool
}

func parseObserverArgs(args []string) (observerOptions, error) {
	f := flag.NewFlagSet("cpu-limits-observer", flag.ContinueOnError)
	f.SetOutput(os.Stderr)
	root := f.String("cgroup-root", "", " ")
	namespace := f.String("namespace", "", "")
	node := f.String("node", "", "")
	runID := f.String("run-id", "", "")
	inventory := f.String("inventory", "", "")
	listen := f.String("listen", "127.0.0.1:9100", "")

	allowPodNetwork := f.Bool("allow-pod-network", false, "")
	if err := f.Parse(args); err != nil {
		return observerOptions{}, err
	}

	if f.NArg() != 0 || *root == "" || *namespace == "" || *node == "" || *runID == "" || *inventory == "" {
		return observerOptions{}, errors.New("cgroup-root, namespace, node, run-id and inventory are required")
	}

	return observerOptions{
		root:            *root,
		namespace:       *namespace,
		node:            *node,
		runID:           *runID,
		inventory:       *inventory,
		listen:          *listen,
		allowPodNetwork: *allowPodNetwork,
	}, nil
}

func validateObserverListen(listen string, allowPodNetwork bool) error {
	host, port, err := net.SplitHostPort(listen)

	ip := net.ParseIP(host)
	if err != nil || ip == nil || port == "" || (!ip.IsLoopback() && (!allowPodNetwork || !ip.IsUnspecified())) {
		return errors.New("listen requires loopback or explicit pod-network wildcard")
	}

	return nil
}

func observerHandler(opts observerOptions) (http.Handler, error) {
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}

	config.Timeout = 10 * time.Second

	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}

	h := cpuobserver.Handler{
		Root:      opts.root,
		Node:      opts.node,
		Inventory: cpuobserver.LiveSource(client, opts.root, opts.inventory, opts.namespace, opts.node, opts.runID),
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-K8labs-Qualification", "unqualified")
		h.ServeHTTP(w, r)
	}), nil
}

func serveObserver(ctx context.Context, server *http.Server, done <-chan error) error {
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}

		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		err := server.Shutdown(shutdown)
		if err != nil {
			_ = server.Close()
			return err
		}

		serveErr := <-done
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			return serveErr
		}

		return nil
	}
}

func run(ctx context.Context, args []string) (retErr error) {
	opts, err := parseObserverArgs(args)
	if err != nil {
		return err
	}

	if err := validateObserverListen(opts.listen, opts.allowPodNetwork); err != nil {
		return err
	}

	handler, err := observerHandler(opts)
	if err != nil {
		return err
	}

	listener, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return err
	}
	defer func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			retErr = errors.Join(retErr, err)
		}
	}()

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()

	return serveObserver(ctx, server, done)
}
func main() { os.Exit(mainExit()) }

func mainExit() int {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-limits-observer:", err)
		return 1
	}

	return 0
}

// Command cpu-limits-inventory publishes explicit, unqualified observer targets.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuobserver"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type inventoryOptions struct {
	root, input, kube, selected string
}

func parseInventoryArgs(args []string) (inventoryOptions, error) {
	f := flag.NewFlagSet("cpu-limits-inventory", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("root", "", "")
	input := f.String("input", "", "")
	kube := f.String("kubeconfig", "", "")

	selected := f.String("context", "", "")
	if err := f.Parse(args); err != nil {
		return inventoryOptions{}, err
	}

	if f.NArg() != 0 || *root == "" || *input == "" || *kube == "" || *selected == "" {
		return inventoryOptions{}, errors.New("root, input, kubeconfig and explicit context are required")
	}

	return inventoryOptions{root: *root, input: *input, kube: *kube, selected: *selected}, nil
}

func readLiveInventory(path string) (cpuobserver.LiveInventory, error) {
	raw, err := evidencefile.ReadJSON(path, 4<<20)
	if err != nil {
		return cpuobserver.LiveInventory{}, err
	}

	var inv cpuobserver.LiveInventory

	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()

	if err := d.Decode(&inv); err != nil {
		return cpuobserver.LiveInventory{}, err
	}

	return inv, nil
}

func validateInventoryHost(restConfig *rest.Config) error {
	u, err := url.Parse(restConfig.Host)
	if err != nil || u.Scheme != "https" || u.Host == "" || restConfig.Insecure || restConfig.ExecProvider != nil ||
		restConfig.AuthProvider != nil {
		return errors.New("explicit HTTPS credentials without exec auth are required")
	}

	return nil
}

func loadInventoryClient(kube, selected string) (*kubernetes.Clientset, error) {
	rawConfig, err := evidencefile.Read(kube, 4<<20)
	if err != nil {
		return nil, err
	}

	config, err := clientcmd.Load(rawConfig)
	if err != nil {
		return nil, err
	}

	if _, ok := config.Contexts[selected]; !ok {
		return nil, errors.New("selected kubeconfig context missing")
	}

	override := &clientcmd.ConfigOverrides{CurrentContext: selected}

	restConfig, err := clientcmd.NewNonInteractiveClientConfig(*config, selected, override, nil).ClientConfig()
	if err != nil {
		return nil, err
	}

	if err := validateInventoryHost(restConfig); err != nil {
		return nil, err
	}

	restConfig.Timeout = 10 * time.Second

	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, err
	}

	return client, nil
}

func run(ctx context.Context, args []string, out io.Writer) error {
	opts, err := parseInventoryArgs(args)
	if err != nil {
		return err
	}

	inv, err := readLiveInventory(opts.input)
	if err != nil {
		return err
	}

	client, err := loadInventoryClient(opts.kube, opts.selected)
	if err != nil {
		return err
	}

	if err := cpuobserver.PublishInventory(ctx, opts.root, client, inv); err != nil {
		return err
	}

	_, err = fmt.Fprintln(out, "published unqualified observer inventory")

	return err
}
func main() { os.Exit(mainExit()) }

func mainExit() int {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-limits-inventory:", err)
		return 1
	}

	return 0
}

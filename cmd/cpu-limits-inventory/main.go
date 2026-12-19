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
	"k8s.io/client-go/tools/clientcmd"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuobserver"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func run(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-limits-inventory", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("root", "", "")
	input := f.String("input", "", "")
	kube := f.String("kubeconfig", "", "")
	selected := f.String("context", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *root == "" || *input == "" || *kube == "" || *selected == "" {
		return errors.New("root, input, kubeconfig and explicit context are required")
	}
	raw, err := evidencefile.ReadJSON(*input, 4<<20)
	if err != nil {
		return err
	}
	var inv cpuobserver.LiveInventory
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&inv); err != nil {
		return err
	}
	rawConfig, err := evidencefile.Read(*kube, 4<<20)
	if err != nil {
		return err
	}
	config, err := clientcmd.Load(rawConfig)
	if err != nil {
		return err
	}
	if _, ok := config.Contexts[*selected]; !ok {
		return errors.New("selected kubeconfig context missing")
	}
	override := &clientcmd.ConfigOverrides{CurrentContext: *selected}
	restConfig, err := clientcmd.NewNonInteractiveClientConfig(*config, *selected, override, nil).ClientConfig()
	if err != nil {
		return err
	}
	u, err := url.Parse(restConfig.Host)
	if err != nil || u.Scheme != "https" || u.Host == "" || restConfig.Insecure || restConfig.ExecProvider != nil ||
		restConfig.AuthProvider != nil {
		return errors.New("explicit HTTPS credentials without exec auth are required")
	}
	restConfig.Timeout = 10 * time.Second
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return err
	}
	if err := cpuobserver.PublishInventory(ctx, *root, client, inv); err != nil {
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

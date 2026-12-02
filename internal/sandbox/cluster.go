package sandbox

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const inCluster = "/var/run/secrets/kubernetes.io/serviceaccount"

// Cluster is a Kubernetes cluster's API, as the pod Graft runs in reaches
// it, and the namespace its sandboxes are made in.
type Cluster struct {
	// API is the cluster's API address and Token reads the credential for
	// it; HTTP trusts the cluster's certificate.
	API   string
	Token func() (string, error)
	HTTP  *http.Client
	// Namespace is where the sandboxes are made.
	Namespace string
}

// ThisCluster is the cluster the pod Graft runs in, with the pod's own
// service account; namespace empty is the pod's own.
func ThisCluster(namespace string) (Cluster, error) {
	ca, err := os.ReadFile(inCluster + "/ca.crt")
	if err != nil {
		return Cluster{}, fmt.Errorf("the cluster's certificate: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return Cluster{}, errors.New("the cluster's certificate is not PEM")
	}
	if namespace == "" {
		ns, err := os.ReadFile(inCluster + "/namespace")
		if err != nil {
			return Cluster{}, fmt.Errorf("the pod's namespace: %w", err)
		}
		namespace = strings.TrimSpace(string(ns))
	}
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" {
		return Cluster{}, errors.New("not in a cluster: KUBERNETES_SERVICE_HOST is unset")
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return Cluster{
		API: "https://" + host + ":" + port,
		// The token rotates; read it on every call.
		Token: func() (string, error) {
			b, err := os.ReadFile(inCluster + "/token")
			return strings.TrimSpace(string(b)), err
		},
		HTTP:      &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}},
		Namespace: namespace,
	}, nil
}

// call sends one request to the cluster's API, with contentType for a
// body when one is given.
func (k Cluster) call(ctx context.Context, method, path string, in, out any) (int, error) {
	return k.callAs(ctx, method, path, "application/json", in, out)
}

func (k Cluster) callAs(ctx context.Context, method, path, contentType string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.API+path, body)
	if err != nil {
		return 0, err
	}
	tok, err := k.Token()
	if err != nil {
		return 0, fmt.Errorf("the cluster token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if in != nil {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := k.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if res.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return res.StatusCode, fmt.Errorf("%s %s: %d: %s", method, path, res.StatusCode, msg)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return res.StatusCode, err
		}
	}
	return res.StatusCode, nil
}

// podAddress is how a pod's workspace is reached at its address.
func podAddress(ip string, port int) string {
	if strings.Contains(ip, ":") {
		ip = "[" + ip + "]"
	}
	return fmt.Sprintf("http://%s:%d", ip, port)
}

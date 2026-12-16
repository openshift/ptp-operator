// Command event-consumer is a minimal cloud-event-proxy (O-RAN v2 REST API)
// subscriber used by the profiling harness (hack/profiling). It subscribes to
// one resource address and prints every event it receives to stdout, one JSON
// document per line; the harness greps that output to detect lock-state
// transitions. Keeping a live subscriber also exercises cloud-event-proxy's
// event-delivery path, so its pprof profiles are not idle.
//
// Before subscribing it deletes any earlier subscription with the same
// EndpointUri and ResourceAddress (left by a previous run that was killed;
// cloud-event-proxy rejects duplicates with 409), and it deletes its own
// subscription on SIGINT/SIGTERM. Other subscriptions are never touched.
//
// The subscription's EndpointUri is http://localhost:<port>/event, so the
// binary must run in cloud-event-proxy's network namespace; the harness injects
// it into the cloud-event-proxy container with kubectl exec. It uses only the
// standard library so it can be built statically (CGO_ENABLED=0) and copied
// into minimal images.
//
// With --current-state it instead queries the resource's CurrentState once and
// exits.
package main

import (
	"encoding/json"
	"flag"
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

// Bounded clients, so a stalled cloud-event-proxy cannot hang the consumer.
// The timeout covers the whole exchange, including reading the body.
var (
	apiClient      = &http.Client{Timeout: 15 * time.Second}
	shutdownClient = &http.Client{Timeout: 5 * time.Second} // exit promptly on SIGTERM
)

func main() {
	port := flag.Int("port", 9090, "Port for the consumer HTTP server")
	apiURL := flag.String("api-url", "http://localhost:9043", "Cloud-event-proxy API base URL")
	resource := flag.String("resource", "", "O-RAN resource address to subscribe to")
	currentState := flag.Bool("current-state", false, "Query CurrentState and exit")
	flag.Parse()

	if *resource == "" {
		log.Fatal("--resource is required")
	}

	baseURL := strings.TrimRight(*apiURL, "/")

	if *currentState {
		queryCurrentState(baseURL, *resource)
		return
	}

	subscribe(baseURL, *resource, *port)
}

func queryCurrentState(baseURL, resource string) {
	url := fmt.Sprintf("%s/api/ocloudNotifications/v2%s/CurrentState", baseURL, resource)
	resp, err := apiClient.Get(url)
	if err != nil {
		log.Fatalf("CurrentState request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Fatalf("CurrentState returned %d", resp.StatusCode)
	}

	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
}

func subscribe(baseURL, resource string, port int) {
	http.HandleFunc("/event", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintln(os.Stdout, string(body))
		w.WriteHeader(http.StatusNoContent)
	})

	go func() {
		addr := fmt.Sprintf(":%d", port)
		log.Printf("consumer listening on %s", addr)
		if err := http.ListenAndServe(addr, nil); err != nil {
			log.Fatalf("consumer server error: %v", err)
		}
	}()

	subsURL := baseURL + "/api/ocloudNotifications/v2/subscriptions"
	endpointURI := fmt.Sprintf("http://localhost:%d/event", port)
	deleteStale(subsURL, endpointURI, resource)

	subBody, _ := json.Marshal(subscription{EndpointURI: endpointURI, Resource: resource})
	resp, err := apiClient.Post(subsURL, "application/json", strings.NewReader(string(subBody)))
	if err != nil {
		log.Fatalf("subscription request failed: %v", err)
	}
	var sub subscription
	decErr := json.NewDecoder(resp.Body).Decode(&sub)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		log.Fatalf("subscription returned %d", resp.StatusCode)
	}
	if decErr != nil || sub.ID == "" {
		log.Printf("subscribed to %s (no subscription id in response; it will not be removed on exit)", resource)
	} else {
		log.Printf("subscribed to %s (id %s)", resource, sub.ID)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	if sub.ID != "" {
		deleteSubscription(shutdownClient, subsURL, sub.ID)
	}
}

type subscription struct {
	ID          string `json:"SubscriptionId,omitempty"`
	EndpointURI string `json:"EndpointUri"`
	Resource    string `json:"ResourceAddress"`
}

// deleteStale removes existing subscriptions for this consumer's endpoint and
// resource. Failures are logged, not fatal: the subscribe that follows reports
// any real problem.
func deleteStale(subsURL, endpointURI, resource string) {
	resp, err := apiClient.Get(subsURL)
	if err != nil {
		log.Printf("listing subscriptions failed: %v", err)
		return
	}
	defer resp.Body.Close()
	var subs []subscription
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&subs) != nil {
		log.Printf("listing subscriptions returned %d; not removing stale ones", resp.StatusCode)
		return
	}
	for _, s := range subs {
		if s.EndpointURI == endpointURI && s.Resource == resource && s.ID != "" {
			deleteSubscription(apiClient, subsURL, s.ID)
		}
	}
}

func deleteSubscription(client *http.Client, subsURL, id string) {
	req, err := http.NewRequest(http.MethodDelete, subsURL+"/"+id, nil)
	if err != nil {
		log.Printf("deleting subscription %s: %v", id, err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("deleting subscription %s: %v", id, err)
		return
	}
	resp.Body.Close()
	log.Printf("deleted subscription %s (status %d)", id, resp.StatusCode)
}

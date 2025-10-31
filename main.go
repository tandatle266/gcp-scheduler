package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	container "google.golang.org/api/container/v1"
	sqladmin "google.golang.org/api/sqladmin/v1"
)

type RequestMessage struct {
	Action      string `json:"action"`
	ProjectID   string `json:"project_id"`
	InstanceID  string `json:"instance_id"`
	ClusterName string `json:"cluster_name"`
	Region      string `json:"region"`
	NodePool    string `json:"node_pool"`
	NodeCount   int    `json:"node_count"`
}

type GoogleChatMessage struct {
	Text string `json:"text"`
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	http.HandleFunc("/", handleRequest)
	http.HandleFunc("/health", healthCheck)

	log.Printf("Server starting on port %s", port)
	if err := http.ListenAndServe(":"+port, nil); err != nil {
		log.Fatal(err)
	}
}

func healthCheck(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("OK"))
}

func handleRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Only POST method allowed", http.StatusMethodNotAllowed)
		return
	}

	apiKey := r.Header.Get("X-API-Key")
	expectedAPIKey := os.Getenv("API_KEY")

	if apiKey == "" || apiKey != expectedAPIKey {
		log.Printf("Invalid or missing API key")
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	var msg RequestMessage
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	var resultMsg string

	if msg.InstanceID != "" {
		if err := handleCloudSQL(ctx, msg); err != nil {
			resultMsg = fmt.Sprintf("❌ Cloud SQL %s failed: %v", msg.Action, err)
			sendGoogleChat(resultMsg)
			http.Error(w, resultMsg, http.StatusInternalServerError)
			return
		}
		resultMsg = fmt.Sprintf("✅ Cloud SQL instance '%s' %s successfully", msg.InstanceID, msg.Action)
		log.Println(resultMsg)
	}

	if msg.ClusterName != "" && msg.NodePool != "" {
		if err := handleGKE(ctx, msg); err != nil {
			gkeMsg := fmt.Sprintf("❌ GKE %s failed: %v", msg.Action, err)
			sendGoogleChat(gkeMsg)
			http.Error(w, gkeMsg, http.StatusInternalServerError)
			return
		}
		action := "scaled to 0 nodes"
		if msg.Action == "start" {
			action = fmt.Sprintf("scaled to %d nodes", msg.NodeCount)
		}
		resultMsg += fmt.Sprintf("\n✅ GKE cluster '%s' node pool '%s' %s",
			msg.ClusterName, msg.NodePool, action)
		log.Println(resultMsg)
	}

	sendGoogleChat(resultMsg)

	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": resultMsg,
	})
}

func handleCloudSQL(ctx context.Context, msg RequestMessage) error {
	sqlService, err := sqladmin.NewService(ctx)
	if err != nil {
		return fmt.Errorf("sqladmin.NewService: %v", err)
	}

	policy := "NEVER"
	if msg.Action == "start" {
		policy = "ALWAYS"
	}

	dbInstance := &sqladmin.DatabaseInstance{
		Settings: &sqladmin.Settings{
			ActivationPolicy: policy,
		},
	}

	op, err := sqlService.Instances.Patch(msg.ProjectID, msg.InstanceID, dbInstance).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("instances.Patch: %v", err)
	}

	log.Printf("Cloud SQL operation started: %s", op.Name)
	return nil
}

func handleGKE(ctx context.Context, msg RequestMessage) error {
	gkeService, err := container.NewService(ctx)
	if err != nil {
		return fmt.Errorf("container.NewService: %v", err)
	}

	nodeCount := int64(0)
	if msg.Action == "start" {
		nodeCount = int64(msg.NodeCount)
		if nodeCount == 0 {
			nodeCount = 1
		}
	}

	nodePoolPath := fmt.Sprintf("projects/%s/locations/%s/clusters/%s/nodePools/%s",
		msg.ProjectID, msg.Region, msg.ClusterName, msg.NodePool)

	req := &container.SetNodePoolSizeRequest{
		NodeCount: nodeCount,
	}

	op, err := gkeService.Projects.Locations.Clusters.NodePools.SetSize(nodePoolPath, req).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("nodePool.SetSize: %v", err)
	}

	log.Printf("GKE operation started: %s", op.Name)
	return nil
}

func sendGoogleChat(message string) {
	webhookURL := os.Getenv("GOOGLE_CHAT_WEBHOOK")
	if webhookURL == "" {
		log.Println("GOOGLE_CHAT_WEBHOOK not set, skipping notification")
		return
	}

	timestamp := time.Now().Format("2006-01-02 15:04:05 MST")
	fullMessage := fmt.Sprintf("🤖 *GCP Scheduler Notification*\n\n%s\n\n_Time: %s_", message, timestamp)

	chatMsg := GoogleChatMessage{
		Text: fullMessage,
	}

	jsonData, _ := json.Marshal(chatMsg)
	resp, _ := http.Post(webhookURL, "application/json", bytes.NewBuffer(jsonData))
	if resp != nil {
		defer resp.Body.Close()
	}

	log.Println("Google Chat notification sent")
}

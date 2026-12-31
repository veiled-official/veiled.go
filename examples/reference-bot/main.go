package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	veiled "github.com/veiled-official/veiled.go"
)

func main() {
	token := os.Getenv("VEILED_BOT_TOKEN")
	if token == "" {
		log.Fatal("VEILED_BOT_TOKEN environment variable is required")
	}
	apiBase := os.Getenv("VEILED_API_BASE")
	gatewayURL := os.Getenv("VEILED_GATEWAY_URL")
	appID := os.Getenv("VEILED_APP_ID")
	pubKey := os.Getenv("VEILED_PUBLIC_KEY")

	client := veiled.NewClient(token, veiled.WithAPIBase(apiBase))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	me, err := client.GetCurrentUser(ctx)
	if err != nil {
		log.Fatalf("failed to fetch @me: %v", err)
	}
	log.Printf("Logged in as %s (%s)", me.Username, me.ID)

	if appID != "" {
		_, err := client.CreateGlobalCommand(ctx, appID, veiled.ApplicationCommand{
			Name:        "ping",
			Description: "Check Veiled bot latency",
		})
		if err != nil {
			log.Printf("warning: failed to register /ping command: %v", err)
		}
	}

	if pubKey != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/interactions", func(w http.ResponseWriter, r *http.Request) {
			body, ok := veiled.VerifyInteractionRequest(r, pubKey)
			if !ok {
				http.Error(w, "invalid signature", http.StatusUnauthorized)
				return
			}
			var interaction struct {
				Type int `json:"type"`
			}
			if err := json.Unmarshal(body, &interaction); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if interaction.Type == 1 {
				_, _ = w.Write([]byte(`{"type":1}`))
				return
			}
			_, _ = w.Write([]byte(`{"type":4,"data":{"content":"Pong from veiled.go!"}}`))
		})
		srv := &http.Server{Addr: ":8080", Handler: mux}
		go func() {
			log.Println("Listening for interactions on :8080/interactions")
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("interactions server error: %v", err)
			}
		}()
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
		}()
	}

	gw := veiled.NewGatewayClient(veiled.GatewayConfig{
		Token:      token,
		GatewayURL: gatewayURL,
		Intents:    veiled.IntentGuilds | veiled.IntentGuildMessages | veiled.IntentMessageContent,
		OnDispatch: func(eventName string, data json.RawMessage) {
			switch eventName {
			case "READY":
				var ready veiled.ReadyEvent
				if err := json.Unmarshal(data, &ready); err == nil {
					log.Printf("Gateway READY (session=%s)", ready.SessionID)
				}
			case "MESSAGE_CREATE":
				var msg veiled.Message
				if err := json.Unmarshal(data, &msg); err != nil {
					return
				}
				if msg.Author != nil && msg.Author.Bot {
					return
				}
				if msg.Content == "!ping" {
					_, err := client.CreateMessage(ctx, msg.ChannelID, veiled.MessageCreateParams{
						Content: fmt.Sprintf("Pong! (via veiled.go v%s)", veiled.Version),
					})
					if err != nil {
						log.Printf("reply error: %v", err)
					}
				}
			}
		},
		OnError: func(err error) {
			log.Printf("gateway error: %v", err)
		},
	})

	if err := gw.Connect(ctx); err != nil {
		log.Fatalf("gateway connect failed: %v", err)
	}
	defer func() { _ = gw.Close() }()

	<-ctx.Done()
	log.Println("Shutting down reference bot...")
}

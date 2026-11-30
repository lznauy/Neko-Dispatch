package wecom

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
)

func TestRecentGroupsWithBotCredential(t *testing.T) {
	var authentications, queries int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		switch r.URL.Path {
		case "/cgi-bin/aibot/cli/get_cli_config":
			var input struct {
				Bot              string `json:"bot_id"`
				Source           int    `json:"bind_source"`
				Time             int64
				Nonce, Signature string
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			signature := sha256.Sum256([]byte("secret" + "testbot" + strconv.FormatInt(input.Time, 10) + input.Nonce))
			if input.Bot != "testbot" || input.Source != 1 || input.Nonce == "" || input.Signature != fmt.Sprintf("%x", signature) || r.Header.Get("Authorization") != "" {
				t.Error("incorrect bootstrap")
			}
			authentications++
			fmt.Fprintf(w, `{"errcode":0,"token":"token%d"}`, authentications)
		case "/cli/message/aibot/sessions/list":
			queries++
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["payload"] != "{}" || r.Header.Get("Authorization") != fmt.Sprintf("Bearer token%d", authentications) {
				t.Error("incorrect directory request")
			}
			if queries == 2 {
				fmt.Fprint(w, `{"results_json":"{\"error\":{\"code\":853004}}"}`)
				return
			}
			if queries == 4 {
				fmt.Fprint(w, `{"errcode":850002,"errmsg":"no authorization"}`)
				return
			}
			result := `{"sessions":[{"chat_type":"group","chat_id":"g","chat_name":"支持群"},{"chat_type":"single","chat_id":"u","chat_name":"同事"},{"chat_type":"group","chat_id":"empty","chat_name":""}]}`
			envelope, _ := json.Marshal(map[string]string{"result": result})
			json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "results_json": string(envelope)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	d := chatDirectory{botID: "testbot", secret: "secret", client: server.Client(), base: server.URL}
	for i := 0; i < 2; i++ {
		names, err := d.names(t.Context(), nil)
		if err != nil || len(names) != 2 || names[ChatRef{"group", "g"}] != "支持群" || names[ChatRef{"single", "u"}] != "同事" {
			t.Fatal(names, err)
		}
	}
	if authentications != 2 || queries != 3 {
		t.Fatal(authentications, queries)
	}
	if _, err := d.names(t.Context(), nil); !errors.Is(err, ErrDirectoryUnauthorized) || d.token != "" {
		t.Fatal(err)
	}
}

func TestSenderNamesOnlyAcceptExactTypedIdentities(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(fmt.Sprintf("denied=%t", denied), func(t *testing.T) {
			var queries int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var data string
				switch r.URL.Path {
				case "/cli/message/aibot/sessions/list":
					data = `{"sessions":[{"chat_type":"group","chat_id":"same","chat_name":"研发群"},{"chat_type":"single","chat_id":"known","chat_name":"小郑"}]}`
				case "/cli/contact/users/search":
					queries++
					var envelope struct{ Payload string }
					var search struct{ Keywords []string }
					if json.NewDecoder(r.Body).Decode(&envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &search) != nil || !slices.Equal(search.Keywords, []string{"same", "unmatched"}) {
						t.Error("unexpected contact query", search.Keywords)
					}
					if denied {
						fmt.Fprint(w, `{"errcode":850002}`)
						return
					}
					data = `{"users":[{"userid":"same","name":"小林"},{"userid":"different","name":"unmatched","alias":"unmatched"}]}`
				default:
					t.Error("unexpected request")
					http.NotFound(w, r)
					return
				}
				envelope, _ := json.Marshal(map[string]string{"result": data})
				json.NewEncoder(w).Encode(map[string]string{"results_json": string(envelope)})
			}))
			defer server.Close()
			d := chatDirectory{base: server.URL, token: "fixture", client: server.Client()}
			names, err := d.names(t.Context(), []string{"known", "same", "unmatched"})
			if queries != 1 || (err != nil) != denied || errors.Is(err, ErrContactsUnauthorized) != denied {
				t.Fatal(queries, err)
			}
			if names[ChatRef{"group", "same"}] != "研发群" || names[ChatRef{"single", "known"}] != "小郑" || names[ChatRef{"single", "unmatched"}] != "" {
				t.Fatal(names)
			}
			want := "小林"
			if denied {
				want = ""
			}
			if names[ChatRef{"single", "same"}] != want {
				t.Fatal(names)
			}
		})
	}
}

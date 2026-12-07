package rag_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/rag"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useQuotaService makes the stack ask a fake quota service, which admits
// everything until the test says otherwise.
func useQuotaService(t *testing.T) *rag.FakeQuotaService {
	t.Helper()
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	return quota
}

// askedCompletions counts the chat completions that reached openRAG.
func askedCompletions(r *ragTest) int {
	return r.fake.Rec.Count(http.MethodPost, "/v1/chat/completions")
}

func TestQueryAsksAdmissionOfTheInstance(t *testing.T) {
	for _, tt := range []struct {
		name   string
		direct bool
		detail string
	}{
		{"from the documents", false, "cozy-stack.rag"},
		{"without the documents", true, "cozy-stack.direct"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRAGTest(t)
			quota := useQuotaService(t)
			query := newConversation(t, r, "conversation-admitted", "Quel est le budget du projet Atlas ?")
			query.DirectLLM = tt.direct

			require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

			require.Len(t, quota.Requests(), 1, "one admission for the query")
			assert.Equal(t, map[string]interface{}{
				"user":           "instance:" + r.inst.Domain,
				"service":        "cozy-stack",
				"service_detail": tt.detail,
				"initiator":      "user",
			}, quota.Requests()[0].Body)
			assert.Equal(t, 1, askedCompletions(r), "admitted: openRAG answers")
			assert.Equal(t, []string{rag.UserRole, rag.AssistantRole}, roles(t, r, query.DocID))
		})
	}
}

func TestQueryRefusedByTheQuotaIsNotSentToOpenRAG(t *testing.T) {
	for _, tt := range []struct {
		name   string
		direct bool
	}{
		{"from the documents", false},
		{"without the documents", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRAGTest(t)
			quota := useQuotaService(t)
			quota.Refuse("week", "2026-12-13T23:00:00Z", 291600)
			query := newConversation(t, r, "conversation-refused", "Quel est le budget du projet Atlas ?")
			query.DirectLLM = tt.direct
			events := subscribeEvents(t, r)

			err := rag.Query(context.Background(), r.inst, rag.TestingLogger(), query)

			require.NoError(t, err, "the job did what it had to: the user is told")
			assert.Zero(t, askedCompletions(r), "openRAG is not asked")
			assert.Equal(t, []map[string]interface{}{{
				"_id":       "conversation-refused-q",
				"object":    "error",
				"message":   "AI usage limit reached: week window. It resets at 2026-12-13T23:00:00Z.",
				"type":      "ai_quota_exceeded",
				"window":    "week",
				"resets_at": "2026-12-13T23:00:00Z",
			}}, events(), "the error event of the chat carries the window and when it resets")
			assert.Equal(t, []string{rag.UserRole}, roles(t, r, query.DocID), "no answer is saved")
		})
	}
}

// A refusal leaves the conversation as it was: the user asks again when the
// window has reset, and the question is answered.
func TestQueryRefusedByTheQuotaIsAnsweredWhenTheQuotaIsBack(t *testing.T) {
	r := newRAGTest(t)
	quota := useQuotaService(t)
	quota.Refuse("session", "2026-12-07T10:30:12Z", 7212)
	query := newConversation(t, r, "conversation-asked-again", "Quel est le budget du projet Atlas ?")
	events := subscribeEvents(t, r)
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	require.Len(t, events(), 1)

	quota.Admit()
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

	assert.Equal(t, 1, askedCompletions(r))
	assert.Equal(t, []string{rag.UserRole, rag.AssistantRole}, roles(t, r, query.DocID))
}

// With the key of the user, the user pays the provider: nothing is counted
// for Twake, so nothing is asked, and the quota does not stop that query.
func TestQueryWithTheKeyOfTheUserIsNotAskedAbout(t *testing.T) {
	for _, tt := range []struct {
		name   string
		direct bool
	}{
		{"from the documents", false},
		{"without the documents", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRAGTest(t)
			quota := useQuotaService(t)
			quota.Refuse("year", "2027-03-01T23:00:00Z", 6184800)
			chat := newChatWithAProvider(t, r, "conversation-with-the-key-of-the-user", "openai")
			query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), DirectLLM: tt.direct}

			require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

			assert.Empty(t, quota.Requests())
			assert.Equal(t, 1, askedCompletions(r))
			assert.NotContains(t, lastCompletion(t, r.fake), "user")
		})
	}
}

// An override without a key is not the key of the user: openRAG may serve the
// call with its own settings, so it is Twake that pays, and the user, who owns
// the account, cannot turn the quota off by leaving the key out.
func TestQueryWithAnAccountWithoutAKeyIsAskedAbout(t *testing.T) {
	for _, account := range []struct {
		name string
		auth map[string]interface{}
	}{
		{"no password", nil},
		{"credentials that cannot be read", map[string]interface{}{"credentials_encrypted": "not-a-valid-blob"}},
	} {
		for _, mode := range []struct {
			name   string
			direct bool
			detail string
		}{
			{"from the documents", false, "cozy-stack.rag"},
			{"without the documents", true, "cozy-stack.direct"},
		} {
			t.Run(account.name+", "+mode.name, func(t *testing.T) {
				r := newRAGTest(t)
				quota := useQuotaService(t)
				quota.Refuse("month", "2026-12-31T23:00:00Z", 1000800)
				chat := newChatWithAnAccount(t, r, "conversation-without-a-key-asked-about", "openai", account.auth)
				query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), DirectLLM: mode.direct}
				events := subscribeEvents(t, r)

				require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

				assert.Equal(t, 1, quota.Asked(mode.detail), "the query is asked about")
				assert.Zero(t, askedCompletions(r), "refused: openRAG is not asked")
				assert.Equal(t, "month", events()[0]["window"])

				quota.Admit()
				require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

				assert.Equal(t, 2, quota.Asked(mode.detail))
				assert.Equal(t, 1, askedCompletions(r))
				assert.Equal(t, "instance:"+r.inst.Domain, lastCompletion(t, r.fake)["user"], "and it names the instance")
			})
		}
	}
}

// The provider of openRAG is not a key of the user: it is Twake that pays.
func TestQueryWithTheProviderOfOpenRAGIsAskedAbout(t *testing.T) {
	r := newRAGTest(t)
	quota := useQuotaService(t)
	quota.Refuse("month", "2026-12-31T23:00:00Z", 1000800)
	chat := newChatWithAProvider(t, r, "conversation-with-the-provider-of-openrag", "openrag")
	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), DirectLLM: true}
	events := subscribeEvents(t, r)

	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

	assert.Equal(t, 1, quota.Asked("cozy-stack.direct"))
	assert.Zero(t, askedCompletions(r))
	assert.Equal(t, "month", events()[0]["window"])
}

// A query that takes two completions (the answer to a call the stack cannot
// make an action of is asked again, without the tools) is one query of the
// user: it is asked about once.
func TestQueryWithActionsAsksAdmissionOnce(t *testing.T) {
	r := newRAGTest(t)
	quota := useQuotaService(t)
	r.fake.Answer = func(call rag.LLMCall) rag.Reply {
		if len(call.Tools) > 0 {
			return rag.Call("delete_everything", `{}`)
		}
		return rag.Text("fake answer")
	}
	query := newActionsConversation(t, r, "conversation-with-actions", "Écris un mail à Paul", testTools(t))

	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

	assert.Equal(t, 2, askedCompletions(r), "the message is answered again, without the tools")
	assert.Equal(t, 1, quota.Asked("cozy-stack.rag"))
}

// The quota is never applied by mistake: without a valid answer the query goes
// on, and without a quota service nothing is asked.
func TestQueryGoesOnWithoutAnAnswerOfTheQuotaService(t *testing.T) {
	r := newRAGTest(t)
	quota := useQuotaService(t)
	quota.Answer(http.StatusInternalServerError, `{"error":"internal"}`)
	failed := admissions(rag.AdmitRAG, "error")
	query := newConversation(t, r, "conversation-quota-down", "Quel est le budget du projet Atlas ?")

	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

	assert.Equal(t, 1, askedCompletions(r))
	assert.Equal(t, []string{rag.UserRole, rag.AssistantRole}, roles(t, r, query.DocID))
	assert.Equal(t, failed+1, admissions(rag.AdmitRAG, "error"))
}

func TestQueryWithoutQuotaServiceAsksNothing(t *testing.T) {
	r := newRAGTest(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Refuse("week", "2026-12-13T23:00:00Z", 291600)
	assert.Empty(t, config.GetConfig().AIQuota.URL, "no ai_quota section in the test config")
	query := newConversation(t, r, "conversation-no-quota-service", "Quel est le budget du projet Atlas ?")

	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))

	assert.Empty(t, quota.Requests())
	assert.Equal(t, 1, askedCompletions(r))
}

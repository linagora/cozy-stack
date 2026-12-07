package rag_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/rag"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/stretchr/testify/require"
)

type completionMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// lastCompletionMessages returns the messages of the last chat completion
// the fake openRAG received.
func lastCompletionMessages(t *testing.T, fake *rag.FakeOpenRAG) []completionMessage {
	t.Helper()
	var body []byte
	for _, req := range fake.Rec.All() {
		if req.Method == http.MethodPost && req.Path == "/v1/chat/completions" {
			body = req.Body
		}
	}
	require.NotNil(t, body, "no chat completion was sent to openRAG")
	var payload struct {
		Messages []completionMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))
	return payload.Messages
}

func TestQuerySendsTheAssistantPromptOnEveryChat(t *testing.T) {
	r := newRAGTest(t)
	assistant := couchdb.JSONDoc{Type: consts.ChatAssistants, M: map[string]interface{}{
		"name":   "Lawyer",
		"prompt": "Answer as a lawyer.",
	}}
	require.NoError(t, couchdb.CreateDoc(r.inst, &assistant))

	// A conversation created by an earlier version of the stack, which saved
	// the prompt of the assistant as a system message.
	chat := rag.ChatConversation{
		DocID: "conversation-with-a-saved-prompt",
		Messages: []rag.ChatMessage{
			{ID: "m0", Role: rag.SystemRole, Content: "Answer as a clerk.", CreatedAt: time.Now()},
			{ID: "m1", Role: rag.UserRole, Content: "Hello", CreatedAt: time.Now()},
		},
		CozyMetadata: metadata.New(),
		Rels: jsonapi.RelationshipMap{"assistant": jsonapi.Relationship{
			Data: map[string]interface{}{"_id": assistant.ID(), "_type": consts.ChatAssistants},
		}},
	}
	require.NoError(t, couchdb.CreateNamedDocWithDB(r.inst, &chat))
	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID()}

	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	require.Equal(t, []completionMessage{
		{Role: rag.SystemRole, Content: "Answer as a lawyer."},
		{Role: rag.UserRole, Content: "Hello"},
	}, lastCompletionMessages(t, r.fake), "the current prompt of the assistant replaces the saved one")

	// The prompt is edited on the assistant: the next query of the same
	// conversation carries the new one.
	assistant.M["prompt"] = "Answer as a doctor."
	require.NoError(t, couchdb.UpdateDoc(r.inst, &assistant))
	require.NoError(t, couchdb.GetDoc(r.inst, consts.ChatConversations, chat.ID(), &chat))
	chat.Messages = append(chat.Messages, rag.ChatMessage{ID: "m3", Role: rag.UserRole, Content: "Again", CreatedAt: time.Now()})
	require.NoError(t, couchdb.UpdateDoc(r.inst, &chat))

	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	require.Equal(t, []completionMessage{
		{Role: rag.SystemRole, Content: "Answer as a doctor."},
		{Role: rag.UserRole, Content: "Hello"},
		{Role: rag.AssistantRole, Content: "fake answer"},
		{Role: rag.UserRole, Content: "Again"},
	}, lastCompletionMessages(t, r.fake))

	// Without a prompt, no system message is sent at all.
	assistant.M["prompt"] = ""
	require.NoError(t, couchdb.UpdateDoc(r.inst, &assistant))
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	messages := lastCompletionMessages(t, r.fake)
	require.NotEmpty(t, messages)
	require.Equal(t, rag.UserRole, messages[0].Role)
}

func TestChatDoesNotSaveTheAssistantPrompt(t *testing.T) {
	r := newRAGTest(t)
	assistant := couchdb.JSONDoc{Type: consts.ChatAssistants, M: map[string]interface{}{
		"name":   "Lawyer",
		"prompt": "Answer as a lawyer.",
	}}
	require.NoError(t, couchdb.CreateDoc(r.inst, &assistant))

	chat, err := rag.Chat(r.inst, rag.ChatPayload{
		ChatConversationID: "conversation-of-a-prompted-assistant",
		Query:              "Hello",
		AssistantID:        assistant.ID(),
	})
	require.NoError(t, err)
	require.Len(t, chat.Messages, 1, "the prompt is read from the assistant at query time, not saved")
	require.Equal(t, rag.UserRole, chat.Messages[0].Role)
}

// lastCompletion returns the body of the last chat completion the fake
// openRAG received.
func lastCompletion(t *testing.T, fake *rag.FakeOpenRAG) map[string]interface{} {
	t.Helper()
	var body []byte
	for _, req := range fake.Rec.All() {
		if req.Method == http.MethodPost && req.Path == "/v1/chat/completions" {
			body = req.Body
		}
	}
	require.NotNil(t, body, "no chat completion was sent to openRAG")
	var payload map[string]interface{}
	require.NoError(t, json.Unmarshal(body, &payload))
	return payload
}

func TestQueryWithoutTheDocumentsAsksTheLLMDirectly(t *testing.T) {
	r := newRAGTest(t)
	// The knowledge base folder of the assistant is not indexed: a query
	// from the documents fails, one without them does not need it.
	assistant := couchdb.JSONDoc{Type: consts.ChatAssistants, M: map[string]interface{}{
		"name":          "Lawyer",
		"prompt":        "Answer as a lawyer.",
		"knowledgeBase": []map[string]string{{"doctype": consts.Files, "dirId": "a-folder-never-indexed"}},
	}}
	require.NoError(t, couchdb.CreateDoc(r.inst, &assistant))
	chat := rag.ChatConversation{
		DocID: "conversation-without-the-documents",
		Messages: []rag.ChatMessage{
			{ID: "m1", Role: rag.UserRole, Content: "Fix the spelling of: helo", CreatedAt: time.Now()},
		},
		CozyMetadata: metadata.New(),
		Rels: jsonapi.RelationshipMap{"assistant": jsonapi.Relationship{
			Data: map[string]interface{}{"_id": assistant.ID(), "_type": consts.ChatAssistants},
		}},
	}
	require.NoError(t, couchdb.CreateNamedDocWithDB(r.inst, &chat))

	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID()}
	require.Error(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query),
		"the documents of the assistant are not indexed")

	query.DirectLLM = true
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	completion := lastCompletion(t, r.fake)
	require.NotContains(t, completion, "model", "a model is the partition of the documents for openRAG")
	require.NotContains(t, completion, "metadata", "nothing to search: no workspace, no web search")
	require.Equal(t, []completionMessage{
		{Role: rag.SystemRole, Content: "Answer as a lawyer."},
		{Role: rag.UserRole, Content: "Fix the spelling of: helo"},
	}, lastCompletionMessages(t, r.fake), "the LLM gets the conversation as it is")

	require.NoError(t, couchdb.GetDoc(r.inst, consts.ChatConversations, chat.ID(), &chat))
	answer := chat.Messages[len(chat.Messages)-1]
	require.Equal(t, rag.AssistantRole, answer.Role)
	require.Equal(t, "fake answer", answer.Content, "the answer of the LLM itself")
	require.Empty(t, answer.Sources)
}

func TestQueryWithoutTheDocumentsKeepsTheWebSearch(t *testing.T) {
	r := newRAGTest(t)
	chat := rag.ChatConversation{
		DocID: "conversation-with-the-web-only",
		Messages: []rag.ChatMessage{
			{ID: "m1", Role: rag.UserRole, Content: "What is the weather?", CreatedAt: time.Now()},
		},
		CozyMetadata: metadata.New(),
	}
	require.NoError(t, couchdb.CreateNamedDocWithDB(r.inst, &chat))

	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), DirectLLM: true, WebSearch: true}
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	completion := lastCompletion(t, r.fake)
	require.NotContains(t, completion, "model")
	require.Equal(t, map[string]interface{}{"websearch": true}, completion["metadata"])
}

func TestQueryNamesTheInstanceAsTheUser(t *testing.T) {
	r := newRAGTest(t)
	chat := rag.ChatConversation{
		DocID: "conversation-naming-the-user",
		Messages: []rag.ChatMessage{
			{ID: "m1", Role: rag.UserRole, Content: "What is in my notes?", CreatedAt: time.Now()},
		},
		CozyMetadata: metadata.New(),
	}
	require.NoError(t, couchdb.CreateNamedDocWithDB(r.inst, &chat))

	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID()}
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	completion := lastCompletion(t, r.fake)
	require.Equal(t, "instance:"+r.inst.Domain, completion["user"])
	require.Equal(t, "ragondin-"+r.inst.Domain, completion["model"], "the partition of the instance, as before")
}

func TestQueryWithoutTheDocumentsNamesTheInstanceAsTheUser(t *testing.T) {
	r := newRAGTest(t)
	chat := rag.ChatConversation{
		DocID: "conversation-without-the-documents-naming-the-user",
		Messages: []rag.ChatMessage{
			{ID: "m1", Role: rag.UserRole, Content: "Fix the spelling of: helo", CreatedAt: time.Now()},
		},
		CozyMetadata: metadata.New(),
	}
	require.NoError(t, couchdb.CreateNamedDocWithDB(r.inst, &chat))

	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), DirectLLM: true}
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	completion := lastCompletion(t, r.fake)
	require.Equal(t, "instance:"+r.inst.Domain, completion["user"])
	require.NotContains(t, completion, "model", "a model is the partition of the documents for openRAG")
}

// theKeyOfTheUser is what the account of an external provider gives openRAG, in
// metadata.llm_override: the model, the URL and the key of the user.
var theKeyOfTheUser = map[string]interface{}{
	"model":    "a-model",
	"base_url": "https://llm.example.test/v1",
	"api_key":  "key-of-the-user",
}

// newChatWithAProvider creates a conversation with an assistant that uses an
// account of the user with an LLM provider: the one of openRAG, or an external
// one that the stack calls with the key of the user.
func newChatWithAProvider(t *testing.T, r *ragTest, docID, providerID string) rag.ChatConversation {
	t.Helper()
	return newChatWithAnAccount(t, r, docID, providerID, map[string]interface{}{"password": "key-of-the-user"})
}

// newChatWithAnAccount is the same with the given `auth` for the account: none
// when it is nil, as for an account the user has not given a password.
func newChatWithAnAccount(t *testing.T, r *ragTest, docID, providerID string, auth map[string]interface{}) rag.ChatConversation {
	t.Helper()
	fields := map[string]interface{}{
		"account_type": providerID,
		"name":         "Provider of the user",
		"data":         map[string]interface{}{"model": "a-model", "baseUrl": "https://llm.example.test/v1"},
	}
	if auth != nil {
		fields["auth"] = auth
	}
	account := couchdb.JSONDoc{Type: consts.Accounts, M: fields}
	require.NoError(t, couchdb.CreateDoc(r.inst, &account))
	assistant := couchdb.JSONDoc{Type: consts.ChatAssistants, M: map[string]interface{}{
		"name": "Assistant of the user",
		"relationships": map[string]interface{}{"provider": map[string]interface{}{"data": map[string]interface{}{
			"_id":      account.ID(),
			"_type":    consts.Accounts,
			"metadata": map[string]interface{}{"providerId": providerID},
		}}},
	}}
	require.NoError(t, couchdb.CreateDoc(r.inst, &assistant))
	chat := rag.ChatConversation{
		DocID: docID,
		Messages: []rag.ChatMessage{
			{ID: "m1", Role: rag.UserRole, Content: "Fix the spelling of: helo", CreatedAt: time.Now()},
		},
		CozyMetadata: metadata.New(),
		Rels: jsonapi.RelationshipMap{"assistant": jsonapi.Relationship{
			Data: map[string]interface{}{"_id": assistant.ID(), "_type": consts.ChatAssistants},
		}},
	}
	require.NoError(t, couchdb.CreateNamedDocWithDB(r.inst, &chat))
	return chat
}

func TestQueryWithTheKeyOfTheUserSendsNoUser(t *testing.T) {
	r := newRAGTest(t)
	chat := newChatWithAProvider(t, r, "conversation-with-the-key-of-the-user", "openai")

	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID()}
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	completion := lastCompletion(t, r.fake)
	require.NotContains(t, completion, "user", "the user pays that provider: nothing to count, and it should not get the instance")
	require.Equal(t, "ragondin-"+r.inst.Domain, completion["model"], "from the documents, as before")
	sent, _ := completion["metadata"].(map[string]interface{})
	require.Equal(t, theKeyOfTheUser, sent["llm_override"], "the query goes with the key of the user")

	// The provider of openRAG is not a key of the user: the instance is named
	chat = newChatWithAProvider(t, r, "conversation-with-the-provider-of-openrag", "openrag")
	query.DocID = chat.ID()
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	completion = lastCompletion(t, r.fake)
	require.Equal(t, "instance:"+r.inst.Domain, completion["user"])
	require.NotContains(t, completion["metadata"], "llm_override")
}

func TestQueryWithoutTheDocumentsWithTheKeyOfTheUserSendsNoUser(t *testing.T) {
	r := newRAGTest(t)
	chat := newChatWithAProvider(t, r, "conversation-without-the-documents-with-the-key-of-the-user", "openai")

	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), DirectLLM: true}
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	completion := lastCompletion(t, r.fake)
	require.NotContains(t, completion, "user", "the user pays that provider: nothing to count, and it should not get the instance")
	require.NotContains(t, completion, "model", "a model is the partition of the documents for openRAG")
	require.Equal(t, map[string]interface{}{"llm_override": theKeyOfTheUser}, completion["metadata"],
		"the query goes with the key of the user")

	// The provider of openRAG is not a key of the user: the instance is named
	chat = newChatWithAProvider(t, r, "conversation-without-the-documents-with-the-provider-of-openrag", "openrag")
	query.DocID = chat.ID()
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	completion = lastCompletion(t, r.fake)
	require.Equal(t, "instance:"+r.inst.Domain, completion["user"])
	require.NotContains(t, completion, "metadata", "no key of the user, nothing to search")
}

func TestQueryWithTheKeyOfTheUserAndTheActionsSendsNoUser(t *testing.T) {
	r := newRAGTest(t)
	tools := []rag.ToolDefinition{{Name: "start_visio", Description: "start a video call"}}
	for _, tt := range []struct {
		name   string
		direct bool
	}{{"documents", false}, {"direct", true}} {
		t.Run(tt.name, func(t *testing.T) {
			chat := newChatWithAProvider(t, r, "conversation-with-the-actions-and-the-key-of-the-user-"+tt.name, "openai")
			query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), DirectLLM: tt.direct, Tools: tools}
			require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
			completion := lastCompletion(t, r.fake)
			require.Contains(t, completion, "tools", "the query that asks for an action")
			require.NotContains(t, completion, "user", "the user pays that provider: nothing to count, and it should not get the instance")
			sent, _ := completion["metadata"].(map[string]interface{})
			require.Equal(t, theKeyOfTheUser, sent["llm_override"], "the query goes with the key of the user")
		})
	}
}

// The user controls its account, so it must not be able to turn the counting
// off by leaving the key out: openRAG gets the model and the URL, and may serve
// the call with its own settings.
func TestQueryWithAnAccountWithoutAKeyNamesTheInstance(t *testing.T) {
	r := newRAGTest(t)
	tools := []rag.ToolDefinition{{Name: "start_visio", Description: "start a video call"}}
	for _, account := range []struct {
		name string
		auth map[string]interface{}
	}{
		{"no password", nil},
		{"an empty password", map[string]interface{}{"password": ""}},
		{"credentials that cannot be read", map[string]interface{}{"credentials_encrypted": "not-a-valid-blob"}},
	} {
		for _, mode := range []struct {
			name   string
			direct bool
		}{{"documents", false}, {"direct", true}} {
			for _, actions := range []struct {
				name  string
				tools []rag.ToolDefinition
			}{{"an answer", nil}, {"an action", tools}} {
				name := account.name + ", " + mode.name + ", " + actions.name
				t.Run(name, func(t *testing.T) {
					docID := "conversation-without-a-key-" + strings.NewReplacer(", ", "-", " ", "-").Replace(name)
					chat := newChatWithAnAccount(t, r, docID, "openai", account.auth)
					query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), DirectLLM: mode.direct, Tools: actions.tools}
					require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
					completion := lastCompletion(t, r.fake)
					require.Equal(t, "instance:"+r.inst.Domain, completion["user"],
						"no key of the user is sent: the call may run on the deployment, and is counted for the instance")
					sent, _ := completion["metadata"].(map[string]interface{})
					require.Equal(t, map[string]interface{}{"model": "a-model", "base_url": "https://llm.example.test/v1"},
						sent["llm_override"], "the model and the URL still go to openRAG, as before")
				})
			}
		}
	}
}

func TestChatValidatesTheOptionsOfAMessage(t *testing.T) {
	without := false
	with := true
	require.NoError(t, rag.ChatPayload{Query: "Hello"}.Validate())
	require.NoError(t, rag.ChatPayload{Query: "Hello", Documents: &without}.Validate())
	require.NoError(t, rag.ChatPayload{Query: "Hello", Documents: &with, AttachmentIDs: []string{"a-file"}}.Validate())
	require.Error(t, rag.ChatPayload{Query: "Hello", Documents: &without, AttachmentIDs: []string{"a-file"}}.Validate(),
		"the attached files are read from the documents")
}

func TestQuerySendsTheInstructionsOfTheClientAsASystemMessage(t *testing.T) {
	r := newRAGTest(t)
	assistant := couchdb.JSONDoc{Type: consts.ChatAssistants, M: map[string]interface{}{
		"name":   "Lawyer",
		"prompt": "Answer as a lawyer.",
	}}
	require.NoError(t, couchdb.CreateDoc(r.inst, &assistant))
	chat := rag.ChatConversation{
		DocID: "conversation-with-instructions",
		Messages: []rag.ChatMessage{
			{ID: "m1", Role: rag.UserRole, Content: "Make it shorter", CreatedAt: time.Now()},
		},
		CozyMetadata: metadata.New(),
		Rels: jsonapi.RelationshipMap{"assistant": jsonapi.Relationship{
			Data: map[string]interface{}{"_id": assistant.ID(), "_type": consts.ChatAssistants},
		}},
	}
	require.NoError(t, couchdb.CreateNamedDocWithDB(r.inst, &chat))
	expected := []completionMessage{
		{Role: rag.SystemRole, Content: "Answer as a lawyer."},
		{Role: rag.SystemRole, Content: "Answer with the text only."},
		{Role: rag.UserRole, Content: "Make it shorter"},
	}

	// From the documents: openRAG takes the leading system messages as
	// custom instructions.
	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID(), Instructions: "Answer with the text only."}
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	require.Contains(t, lastCompletion(t, r.fake), "model")
	require.Equal(t, expected, lastCompletionMessages(t, r.fake))

	// Without the documents: the LLM gets them as one system message. The
	// instructions are not saved: the first query has left none in the
	// conversation.
	require.NoError(t, couchdb.GetDoc(r.inst, consts.ChatConversations, chat.ID(), &chat))
	chat.Messages = chat.Messages[:1]
	require.NoError(t, couchdb.UpdateDoc(r.inst, &chat))
	query.DirectLLM = true
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	require.NotContains(t, lastCompletion(t, r.fake), "model")
	require.Equal(t, []completionMessage{
		{Role: rag.SystemRole, Content: "Answer as a lawyer.\n\nAnswer with the text only."},
		{Role: rag.UserRole, Content: "Make it shorter"},
	}, lastCompletionMessages(t, r.fake))
}

func TestChatLimitsTheInstructionsOfTheClient(t *testing.T) {
	require.NoError(t, rag.ChatPayload{Query: "Hello", Instructions: strings.Repeat("é", 2000)}.Validate())
	require.Error(t, rag.ChatPayload{Query: "Hello", Instructions: strings.Repeat("é", 2001)}.Validate())
}

func TestChatKeepsTheAttributesOfTheClient(t *testing.T) {
	r := newRAGTest(t)
	chat, err := rag.Chat(r.inst, rag.ChatPayload{
		ChatConversationID: "conversation-renamed-by-the-user",
		Query:              "Hello",
	})
	require.NoError(t, err)

	// The client names the conversation and pins it
	var doc couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(r.inst, consts.ChatConversations, chat.ID(), &doc))
	doc.Type = consts.ChatConversations
	doc.M["name"] = "My conversation"
	doc.M["pinned"] = true
	require.NoError(t, couchdb.UpdateDoc(r.inst, &doc))

	// The answer of the first message and a second message are saved
	query := rag.QueryMessage{Task: "chat-completion", DocID: chat.ID()}
	require.NoError(t, rag.Query(context.Background(), r.inst, rag.TestingLogger(), query))
	_, err = rag.Chat(r.inst, rag.ChatPayload{ChatConversationID: chat.ID(), Query: "Again"})
	require.NoError(t, err)

	doc = couchdb.JSONDoc{}
	require.NoError(t, couchdb.GetDoc(r.inst, consts.ChatConversations, chat.ID(), &doc))
	require.Equal(t, "My conversation", doc.M["name"])
	require.Equal(t, true, doc.M["pinned"])
	require.Len(t, doc.M["messages"], 3)
}

func TestChatRetriesTheSaveOnConflict(t *testing.T) {
	r := newRAGTest(t)
	chat, err := rag.Chat(r.inst, rag.ChatPayload{
		ChatConversationID: "conversation-renamed-meanwhile",
		Query:              "Hello",
	})
	require.NoError(t, err)
	writes := 0
	t.Cleanup(rag.SetUpdateConversationForTest(func(inst *instance.Instance, chat *rag.ChatConversation) error {
		writes++
		if writes == 1 {
			// The client renames the conversation between the read and the write
			var doc couchdb.JSONDoc
			require.NoError(t, couchdb.GetDoc(inst, consts.ChatConversations, chat.DocID, &doc))
			doc.Type = consts.ChatConversations
			doc.M["name"] = "My conversation"
			require.NoError(t, couchdb.UpdateDoc(inst, &doc))
		}
		return couchdb.UpdateDoc(inst, chat)
	}))

	_, err = rag.Chat(r.inst, rag.ChatPayload{ChatConversationID: chat.ID(), Query: "Again"})
	require.NoError(t, err)
	require.Equal(t, 2, writes, "the first write conflicts")

	var doc couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(r.inst, consts.ChatConversations, chat.ID(), &doc))
	require.Equal(t, "My conversation", doc.M["name"])
	require.Len(t, doc.M["messages"], 2)
}

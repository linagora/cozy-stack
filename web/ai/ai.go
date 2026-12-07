package ai

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/rag"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

// Chat is the route for asking a chat completion to AI.
func Chat(c echo.Context) error {
	if err := middlewares.AllowWholeType(c, permission.POST, consts.ChatConversations); err != nil {
		return middlewares.ErrForbidden
	}
	var payload rag.ChatPayload
	if err := c.Bind(&payload); err != nil {
		return err
	}
	payload.ChatConversationID = c.Param("id")
	inst := middlewares.GetInstance(c)
	if err := middlewares.AllowWholeType(c, permission.GET, consts.Files); err != nil {
		return middlewares.ErrForbidden
	}
	if err := payload.Validate(); err != nil {
		return jsonapi.BadRequest(err)
	}
	chat, err := rag.Chat(inst, payload)
	if errors.Is(err, rag.ErrResultNotAwaited) {
		return jsonapi.BadRequest(err)
	}
	if err != nil {
		return jsonapi.InternalServerError(err)
	}
	return jsonapi.Data(c, http.StatusAccepted, chat, nil)
}

// CancelChat is the route for stopping the answer to the last message of a
// conversation, when the user stops it.
func CancelChat(c echo.Context) error {
	if err := middlewares.AllowWholeType(c, permission.POST, consts.ChatConversations); err != nil {
		return middlewares.ErrForbidden
	}
	inst := middlewares.GetInstance(c)
	err := rag.CancelChat(inst, c.Param("id"))
	if couchdb.IsNotFoundError(err) {
		return jsonapi.NotFound(err)
	}
	if err != nil {
		return jsonapi.InternalServerError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

func callAI(c echo.Context, path string) (*http.Response, error) {
	if err := middlewares.AllowWholeType(c, permission.POST, consts.ChatConversations); err != nil {
		return nil, middlewares.ErrForbidden
	}
	if path != "v1/tools/execute" && path != "v1/chat/completions" {
		return nil, echo.NewHTTPError(http.StatusForbidden, "Invalid path")
	}
	inst := middlewares.GetInstance(c)

	body, err := io.ReadAll(c.Request().Body)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "Unable to read request body")
	}
	contentType := c.Request().Header.Get("Content-Type")
	if path == "v1/chat/completions" {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "Invalid JSON body")
		}
		var model string
		if raw, ok := payload["model"]; ok {
			if err := json.Unmarshal(raw, &model); err != nil {
				return nil, echo.NewHTTPError(http.StatusBadRequest, "Invalid model")
			}
		}
		if model != "" {
			if model != "ragondin-"+inst.Domain && model != "openrag-"+inst.Domain {
				return nil, echo.NewHTTPError(http.StatusForbidden, "Invalid model")
			}
			if err := middlewares.AllowWholeType(c, permission.GET, consts.Files); err != nil {
				return nil, err
			}
		}
		delete(payload, "metadata")
		// The user of the request is the instance, not what the client says
		payload["user"], err = json.Marshal(rag.InstanceUser(inst))
		if err != nil {
			return nil, err
		}
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		contentType = "application/json"
	}
	// TODO: handle streaming response
	res, err := rag.CallRAGQuery(inst, http.MethodPost, body, path, contentType)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func OpenAICompletion(c echo.Context) error {
	res, err := callAI(c, "v1/chat/completions")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return c.Stream(res.StatusCode, "application/json", res.Body)
}

func ExecuteTool(c echo.Context) error {
	res, err := callAI(c, "v1/tools/execute")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return c.Stream(res.StatusCode, "application/json", res.Body)
}

// Routes sets the routing for the AI tasks.
func Routes(router *echo.Group) {
	router.POST("/chat/conversations/:id", Chat)
	router.POST("/chat/conversations/:id/cancel", CancelChat)
	router.POST("/v1/chat/completions", OpenAICompletion)
	router.POST("/v1/tools/execute", ExecuteTool)
	router.POST("/index/status", IndexStatus)
	router.GET("/index/files/:file-id", IndexFileState)
	router.GET("/index/files/:file-id/content", IndexFileContent)
}

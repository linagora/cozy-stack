package sharings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/pkg/safehttp"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
)

const (
	// Time allowed to write a message to the peer
	writeWait = 10 * time.Second

	// Time allowed to read the next pong message from the peer
	pongWait = 60 * time.Second

	// Send pings to peer with this period. The pong has the rest of pongWait
	// to come back: more than writeWait, as a stack proxying a shared drive
	// answers late while it writes to a slow browser.
	pingPeriod = pongWait / 2

	// Maximum message size allowed from peer
	maxMessageSize = 1024
)

var upgrader = websocket.Upgrader{
	// Don't check the origin of the connexion, we check authorization later
	CheckOrigin:     func(r *http.Request) bool { return true },
	Subprotocols:    []string{"io.cozy.websocket"},
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
}

type wsResponsePayload struct {
	Type string      `json:"type"`
	ID   string      `json:"id"`
	Doc  interface{} `json:"doc,omitempty"`
}

type wsResponse struct {
	Event   string            `json:"event"`
	Payload wsResponsePayload `json:"payload"`
}

type wsErrorPayload struct {
	Status string      `json:"status"`
	Code   string      `json:"code"`
	Title  string      `json:"title"`
	Source interface{} `json:"source"`
}

type wsError struct {
	Event   string         `json:"event"`
	Payload wsErrorPayload `json:"payload"`
}

func unauthorized(cmd interface{}) *wsError {
	return &wsError{
		Event: "error",
		Payload: wsErrorPayload{
			Status: "401 Unauthorized",
			Code:   "unauthorized",
			Title:  "The authentication has failed",
			Source: cmd,
		},
	}
}

func unknownMethod(method string, cmd interface{}) *wsError {
	return &wsError{
		Event: "error",
		Payload: wsErrorPayload{
			Status: "405 Method Not Allowed",
			Code:   "method not allowed",
			Title:  fmt.Sprintf("The %s method is not supported", method),
			Source: cmd,
		},
	}
}

func sendErr(ctx context.Context, errc chan *wsError, e *wsError) {
	select {
	case errc <- e:
	case <-ctx.Done():
	}
}

func upgradeWs(c echo.Context) (*websocket.Conn, error) {
	ws, err := upgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(maxMessageSize)
	if err = ws.SetReadDeadline(time.Now().Add(pongWait)); err != nil {
		return nil, errors.New("SetReadDeadline")
	}
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(pongWait))
	})
	return ws, nil
}

func getPermission(c echo.Context, i *instance.Instance, ws *websocket.Conn) (*permission.Permission, *wsError) {
	var auth map[string]string
	if err := ws.ReadJSON(&auth); err != nil {
		return nil, unknownMethod(auth["method"], auth)
	}
	if strings.ToUpper(auth["method"]) != "AUTH" {
		return nil, unknownMethod(auth["method"], auth)
	}
	if auth["payload"] == "" {
		return nil, unauthorized(auth)
	}
	pdoc, err := middlewares.ParseJWT(c, i, auth["payload"])
	if err != nil {
		return nil, unauthorized(auth)
	}
	return pdoc, nil
}

func wsWrite(ws *websocket.Conn, ch chan *wsResponse, errc chan *wsError) error {
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()

	for {
		select {
		case e, ok := <-errc:
			if !ok { // Websocket has been closed by the client
				return nil
			}
			if err := ws.SetWriteDeadline(time.Now().Add(writeWait)); err != nil {
				return nil
			}
			if err := ws.WriteJSON(e); err != nil {
				return nil
			}
		case res, ok := <-ch:
			if !ok {
				return nil
			}
			if err := ws.SetWriteDeadline(time.Now().Add(writeWait)); err != nil {
				return nil
			}
			if err := ws.WriteJSON(res); err != nil {
				return nil
			}
		case <-ticker.C:
			if err := ws.SetWriteDeadline(time.Now().Add(writeWait)); err != nil {
				return err
			}
			if err := ws.WriteMessage(websocket.PingMessage, []byte{}); err != nil {
				return nil
			}
		}
	}
}

// readUntilClosed reads and drops the frames of the client, then cancels the
// handler once the connection is gone: gorilla answers a close frame and
// handles the pongs only while the connection is read.
func readUntilClosed(ws *websocket.Conn, cancel context.CancelFunc) {
	defer cancel()
	for {
		if _, _, err := ws.NextReader(); err != nil {
			return
		}
	}
}

func filterMapEvents(ctx context.Context, ds *realtime.Subscriber, ch chan *wsResponse, inst *instance.Instance, s *sharing.Sharing) {
	log := inst.Logger().WithNamespace("sharing-realtime")

	eventDoc := func(doc realtime.Doc, root, rootID string) realtime.Doc {
		doc = vfs.RewriteEventPaths(doc, func(id, name, p string) string {
			if s.DrivePathsHidden() {
				return ""
			}
			if id != "" && id == rootID {
				return "/" + name
			}
			return vfs.RelativeToLink([]vfs.LinkRoot{{Path: root}}, p)
		})
		if s.HidesPointers() {
			doc = vfs.HideEventPointerIdentity(doc)
		}
		return doc
	}

	if s.HasFileDriveRoot() {
		rootFileID, err := s.DriveRootID()
		if err != nil {
			log.Errorf("filterMapEvents: missing root file for sharing %s", s.SID)
			return
		}
		log.Debugf("filterMapEvents: watching file %s for sharing %s", rootFileID, s.SID)

		isRoot := func(doc realtime.Doc) bool {
			return doc != nil && doc.ID() == rootFileID
		}
		forwardEvents(ctx, ds, ch, func(e *realtime.Event) (*realtime.Event, bool) {
			if !isRoot(e.Doc) && !isRoot(e.OldDoc) {
				return nil, false
			}
			return &realtime.Event{Verb: e.Verb, Doc: eventDoc(e.Doc, "", rootFileID)}, false
		})
		return
	}

	var dir vfs.DirDoc
	if err := couchdb.GetDoc(inst, consts.Files, s.Rules[0].Values[0], &dir); err != nil {
		log.Errorf("filterMapEvents: failed to get root dir %s: %s", s.Rules[0].Values[0], err)
		return
	}
	// A file doc has no path: its empty Fullpath would match every event.
	if dir.Type != consts.DirType || dir.Fullpath == "" {
		log.Errorf("filterMapEvents: root %s of sharing %s is not a directory", dir.DocID, s.SID)
		return
	}
	log.Debugf("filterMapEvents: watching %s for sharing %s", dir.Fullpath, s.SID)

	forward := func(e *realtime.Event) *realtime.Event {
		return &realtime.Event{Verb: e.Verb, Doc: eventDoc(e.Doc, dir.Fullpath, dir.DocID)}
	}

	// The events can come in any order, and wait behind other moves: each one
	// is matched on its own places, never on the current state of the files.
	match := func(e *realtime.Event) (*realtime.Event, bool) {
		place := placeOf(e.Doc)
		// The path of a notification is chosen by its sender
		notified := e.Verb == realtime.EventNotify
		if e.Doc.ID() == dir.DocID {
			return forward(e), !notified && place.path != dir.Fullpath
		}
		if notified {
			return nil, false
		}
		if place.path == "" {
			log.Warnf("filterMapEvents: %s event with no path for %s", e.Verb, e.Doc.ID())
		}
		if place.in(dir.Fullpath) {
			return forward(e), false
		}
		old := placeOf(e.OldDoc)
		// A folder below a moved one keeps its parent, and it may be the root
		// that has moved: only the moved folder is known to leave the drive.
		if old.in(dir.Fullpath) && (old.parent != place.parent || vfs.IsInTrash(place.path)) {
			// Its new location is not for the members
			gone := &realtime.JSONDoc{Type: e.Doc.DocType(), M: map[string]interface{}{"_id": e.Doc.ID()}}
			return &realtime.Event{Verb: realtime.EventDelete, Doc: gone}, false
		}
		return nil, false
	}

	forwardEvents(ctx, ds, ch, match)
}

// eventPlace is where a revision of an event puts a file or a folder.
type eventPlace struct {
	path, parent, restorePath string
	trashedFile               bool
}

func placeOf(doc realtime.Doc) eventPlace {
	switch d := doc.(type) {
	case *vfs.DirDoc:
		return eventPlace{path: d.Fullpath, parent: d.DirID}
	case *vfs.FileDoc:
		return eventPlace{path: d.EventPath(), parent: d.DirID, restorePath: d.RestorePath, trashedFile: d.Trashed}
	case *realtime.JSONDoc: // through Redis
		place := eventPlace{path: d.Path}
		place.parent, _ = d.M["dir_id"].(string)
		if d.M["type"] == consts.DirType {
			place.path, _ = d.M["path"].(string)
			return place
		}
		place.restorePath, _ = d.M["restore_path"].(string)
		place.trashedFile, _ = d.M["trashed"].(bool)
		return place
	}
	return eventPlace{}
}

// in tells if the place is inside the given folder. A file in the trash is
// still in the folder where it was trashed.
func (place eventPlace) in(root string) bool {
	if place.trashedFile {
		return place.restorePath == root || strings.HasPrefix(place.restorePath, root+"/")
	}
	return strings.HasPrefix(place.path, root+"/")
}

// forwardEvents sends to ch the events of ds that match keeps, in the form it
// returns, until match tells that one is the last, or ctx is done. The websocket
// writer stops reading ch when the client disconnects, so every send must also
// watch ctx.
func forwardEvents(ctx context.Context, ds *realtime.Subscriber, ch chan *wsResponse, match func(*realtime.Event) (*realtime.Event, bool)) {
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-ds.Channel:
			e, last := match(e)
			if e == nil {
				continue
			}
			res := &wsResponse{
				Event: e.Verb,
				Payload: wsResponsePayload{
					Type: e.Doc.DocType(),
					ID:   e.Doc.ID(),
					Doc:  e.Doc,
				},
			}
			select {
			case ch <- res:
			case <-ctx.Done():
				return
			}
			if last {
				return
			}
		}
	}
}

func wsOwner(c echo.Context, inst *instance.Instance, s *sharing.Sharing) error {
	log := inst.Logger().WithNamespace("sharing-realtime")

	ws, err := upgradeWs(c)
	if err != nil {
		return nil
	}
	defer ws.Close()

	ds := realtime.GetHub().Subscriber(inst)
	defer ds.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan *wsError)
	ch := make(chan *wsResponse)

	go func() {
		defer close(errc)
		pdoc, wsErr := getPermission(c, inst, ws)
		if wsErr != nil {
			log.Warnf("wsOwner: AUTH failed for sharing %s", s.SID)
			sendErr(ctx, errc, wsErr)
			return
		}
		for _, rule := range s.Rules {
			for _, value := range rule.Values {
				if !pdoc.Permissions.AllowID(permission.GET, rule.DocType, value) {
					log.Warnf("wsOwner: permission denied for sharing %s", s.SID)
					sendErr(ctx, errc, unauthorized(pdoc))
					return
				}
			}
		}
		go readUntilClosed(ws, cancel)
		ds.Subscribe(consts.Files)
		s.LimitDrivePaths(pdoc)
		filterMapEvents(ctx, ds, ch, inst, s)
	}()

	return wsWrite(ws, ch, errc)
}

// Ws is the API handler for realtime via a websocket connection.
func Ws(c echo.Context) error {
	inst := middlewares.GetInstance(c)
	log := inst.Logger().WithNamespace("sharing-realtime")

	s, err := sharing.FindSharing(inst, c.Param("id"))
	if err != nil {
		return wrapErrors(err)
	}
	if !s.Drive {
		return jsonapi.NotFound(errors.New("not a drive"))
	}

	if s.Owner {
		log.Debugf("Ws: new connection for sharing %s (owner mode)", s.SID)
		return wsOwner(c, inst, s)
	}

	if !s.Active {
		return jsonapi.Forbidden(errors.New("sharing is not active"))
	}
	if len(s.Credentials) == 0 {
		return jsonapi.InternalServerError(errors.New("no credentials"))
	}
	token := s.Credentials[0].DriveToken
	u, err := url.Parse(s.Members[0].Instance)
	if err != nil {
		return jsonapi.InternalServerError(err)
	}

	// Background consumers (like the dataproxy indexer) watch the drive
	// without the user looking at it, so they must not consume the "new"
	// status that feeds the sharings news counter.
	if c.QueryParam("background") != "true" {
		go func() {
			if err := markSharingAsSeen(inst, s); err != nil {
				inst.Logger().WithNamespace("sharing").
					Warnf("markSharingAsSeen failed: %s", err)
			}
		}()
	}

	// XXX Let's try to avoid one http request by cheating a bit. If the two
	// instances are on the same domain (same stack), we can watch directly
	// the real-time events. It helps for performances.
	if owner, err := lifecycle.GetInstance(u.Host); err == nil {
		ownerSide, err := ownerSharingForHijack(owner, s, token)
		if err != nil {
			log.Warnf("Ws: hijack refused for sharing %s: %s", s.SID, err)
			return jsonapi.Forbidden(errors.New("sharing not recognized by the owner"))
		}
		log.Debugf("Ws: new connection for sharing %s (hijack mode, owner=%s)", s.SID, owner.Domain)
		return wsHijack(c, inst, owner, ownerSide)
	}
	log.Debugf("Ws: new connection for sharing %s (proxy mode, owner=%s)", s.SID, u.Host)
	return wsProxy(c, inst, s, token)
}

// ownerSharingForHijack returns the owner's copy of the sharing, once the
// owner has recognized token as the drive token of a ready member, as the
// proxy mode would. The recipient's copy cannot be trusted: PUT /sharings/:id
// lets anyone forge it.
func ownerSharingForHijack(owner *instance.Instance, s *sharing.Sharing, token string) (*sharing.Sharing, error) {
	if token == "" {
		return nil, errors.New("no drive token")
	}
	ownerSide, err := sharing.FindSharing(owner, s.SID)
	if err != nil {
		return nil, err
	}
	if !ownerSide.Owner || !ownerSide.Active || !ownerSide.Drive {
		return nil, errors.New("not an active shared drive on the owner")
	}
	member, err := ownerSide.FindMemberByInteractCode(owner, token)
	if err != nil {
		return nil, err
	}
	if member.Status != sharing.MemberStatusReady {
		return nil, errors.New("member is not ready on the owner")
	}
	return ownerSide, nil
}

func wsHijack(c echo.Context, inst, owner *instance.Instance, s *sharing.Sharing) error {
	log := inst.Logger().WithNamespace("sharing-realtime")

	ws, err := upgradeWs(c)
	if err != nil {
		return nil
	}
	defer ws.Close()

	ds := realtime.GetHub().Subscriber(owner)
	defer ds.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan *wsError)
	ch := make(chan *wsResponse)

	go func() {
		defer close(errc)
		pdoc, wsErr := getPermission(c, inst, ws)
		if wsErr != nil {
			log.Warnf("wsHijack: AUTH failed for sharing %s", s.SID)
			sendErr(ctx, errc, wsErr)
			return
		}
		if !pdoc.Permissions.AllowWholeType(permission.GET, consts.Files) {
			log.Warnf("wsHijack: permission denied for sharing %s", s.SID)
			sendErr(ctx, errc, unauthorized(pdoc))
			return
		}
		go readUntilClosed(ws, cancel)
		ds.Subscribe(consts.Files)
		filterMapEvents(ctx, ds, ch, owner, s)
	}()

	return wsWrite(ws, ch, errc)
}

func wsProxy(c echo.Context, inst *instance.Instance, s *sharing.Sharing, token string) error {
	log := inst.Logger().WithNamespace("sharing-realtime")

	ws, err := upgradeWs(c)
	if err != nil {
		return nil
	}
	defer ws.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan *wsError)
	ch := make(chan *wsResponse)

	go func() {
		defer close(errc)
		pdoc, wsErr := getPermission(c, inst, ws)
		if wsErr != nil {
			log.Warnf("wsProxy: AUTH failed for sharing %s", s.SID)
			sendErr(ctx, errc, wsErr)
			return
		}
		if !pdoc.Permissions.AllowWholeType(permission.GET, consts.Files) {
			log.Warnf("wsProxy: permission denied for sharing %s", s.SID)
			sendErr(ctx, errc, unauthorized(pdoc))
			return
		}
		go readUntilClosed(ws, cancel)

		u, err := url.Parse(s.Members[0].Instance)
		if err != nil {
			return
		}
		var scheme string
		if u.Scheme == "https" {
			scheme = "wss"
		} else {
			scheme = "ws"
		}
		wsURL := url.URL{
			Scheme: scheme,
			Host:   u.Host,
			Path:   fmt.Sprintf("/sharings/drives/%s/realtime", s.SID),
		}

		// The owner can change its instance URL: refuse internal addresses
		dialer := *websocket.DefaultDialer
		dialer.NetDialContext = safehttp.DialContext
		ownerWS, _, err := dialer.DialContext(ctx, wsURL.String(), nil)
		if err != nil {
			if ctx.Err() == nil { // not a client that left during the dial
				log.Errorf("wsProxy: failed to dial owner %s: %s", wsURL.String(), err)
			}
			return
		}
		defer ownerWS.Close()
		// Unblocks the read below when the client goes away
		go func() {
			<-ctx.Done()
			ownerWS.Close()
		}()

		authMsg := map[string]string{
			"method":  "AUTH",
			"payload": token,
		}
		if err := ownerWS.WriteJSON(authMsg); err != nil {
			log.Errorf("wsProxy: failed to send AUTH to owner: %s", err)
			return
		}
		log.Debugf("wsProxy: connected to owner %s for sharing %s", u.Host, s.SID)

		for {
			var msg wsResponse
			if err := ownerWS.ReadJSON(&msg); err != nil {
				return
			}
			select {
			case ch <- &msg:
			case <-ctx.Done():
				return
			}
		}
	}()

	return wsWrite(ws, ch, errc)
}

func markSharingAsSeen(inst *instance.Instance, s *sharing.Sharing) error {
	key := []string{consts.Sharings, s.SID}
	end := []string{key[0], key[1], couchdb.MaxString}
	req := &couchdb.ViewRequest{
		StartKey:    key,
		EndKey:      end,
		IncludeDocs: true,
	}
	var res couchdb.ViewResponse
	err := couchdb.ExecView(inst, couchdb.FilesReferencedByView, req, &res)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return nil
	}
	fs := inst.VFS()
	file, err := fs.FileByID(res.Rows[0].ID)
	if err != nil {
		return err
	}

	if meta, ok := file.Metadata["sharing"].(map[string]interface{}); ok && meta["status"] != "seen" {
		old := file.Clone().(*vfs.FileDoc)
		meta["status"] = "seen"
		return fs.UpdateFileDoc(old, file)
	}
	return nil
}

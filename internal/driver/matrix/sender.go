package matrix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"log/slog"
	"strings"

	"Relify/internal"

	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Send 将事件分发到与其类型匹配的发送路径。
func (m *Matrix) Send(ctx context.Context, node *internal.BridgeNode, evt *internal.Event) ([]internal.SendResult, error) {
	if err := m.requireRunning(); err != nil {
		return nil, err
	}
	if node == nil || evt == nil {
		return nil, fmt.Errorf("Matrix Send Target And Event Empty")
	}
	if evt.Type == internal.TypeMessage {
		return m.sendMessages(ctx, node.RoomID, evt)
	} else if evt.Type == internal.TypeEdit || evt.Type == internal.TypeNotice {
		return m.sendMessages(ctx, node.RoomID, evt)
	} else if evt.Type == internal.TypeReaction {
		return m.sendReaction(ctx, node.RoomID, evt)
	} else if evt.Type == internal.TypeRevoke {
		return m.sendRedact(ctx, node.RoomID, evt)
	}
	return nil, nil
}

// sendMessages 将文本、提及和媒体片段渲染为一条或多条 matrix 消息。
func (m *Matrix) sendMessages(ctx context.Context, roomID string, evt *internal.Event) ([]internal.SendResult, error) {
	intent := m.getGhost(evt.Sender, evt.Platform)
	rid := id.RoomID(roomID)

	var results []internal.SendResult

	var relatesTo *event.RelatesTo
	isEdit := evt.Type == internal.TypeEdit
	relationUsed := false
	if evt.RefID != "" {
		if mappedID, ok := m.api.FindMapping(evt.Platform, evt.RefID, "matrix"); ok {
			if isEdit {
				relatesTo = &event.RelatesTo{Type: event.RelReplace, EventID: id.EventID(mappedID)}
			} else {
				relatesTo = &event.RelatesTo{InReplyTo: &event.InReplyTo{EventID: id.EventID(mappedID)}}
			}
		}
	}
	nextRelation := func() *event.RelatesTo {
		if relatesTo == nil {
			return nil
		}
		if isEdit {
			if relationUsed {
				return nil
			}
			relationUsed = true
		}
		return relatesTo
	}

	var textBuffer strings.Builder
	var htmlBuffer strings.Builder
	var mentionedUsers []id.UserID
	hasText := false

	flushText := func() error {
		if !hasText {
			return nil
		}
		partRelation := nextRelation()
		content := &event.MessageEventContent{
			MsgType:       event.MsgText,
			Body:          textBuffer.String(),
			Format:        event.FormatHTML,
			FormattedBody: htmlBuffer.String(),
			RelatesTo:     partRelation,
		}
		if len(mentionedUsers) > 0 {
			content.Mentions = &event.Mentions{UserIDs: append([]id.UserID(nil), mentionedUsers...)}
		}
		if isEdit {
			content.NewContent = &event.MessageEventContent{MsgType: event.MsgText, Body: content.Body, Format: content.Format, FormattedBody: content.FormattedBody}
		}
		resp, err := intent.SendMessageEvent(ctx, rid, event.EventMessage, content)
		if err != nil {
			return err
		}
		results = append(results, internal.SendResult{MsgID: resp.EventID.String()})
		textBuffer.Reset()
		htmlBuffer.Reset()
		hasText = false
		mentionedUsers = mentionedUsers[:0]
		return nil
	}

	for _, seg := range evt.Segments {
		switch seg.Type {
		case internal.SegText:
			textBuffer.WriteString(seg.Text)
			htmlBuffer.WriteString(html.EscapeString(seg.Text))
			hasText = true
		case internal.SegMention:
			mxid := seg.ID
			if !strings.HasPrefix(mxid, "@") {
				mxid = fmt.Sprintf("@%s%s_%s:%s", m.cfg.AppService.Namespace, m.sanitize(evt.Platform), m.sanitize(seg.ID), m.cfg.Domain)
			}
			textBuffer.WriteString(seg.Text + " ")
			htmlBuffer.WriteString(fmt.Sprintf(`<a href="https://matrix.to/#/%s">%s</a> `, html.EscapeString(mxid), html.EscapeString(seg.Text)))
			mentionedUsers = appendUniqueUserID(mentionedUsers, id.UserID(mxid))
			hasText = true
		case internal.SegImage, internal.SegVideo, internal.SegAudio, internal.SegFile:
			if err := flushText(); err != nil {
				results = append(results, internal.SendResult{Error: err})
			}

			msgID, err := m.sendMedia(ctx, intent, rid, &seg, nextRelation())
			if err != nil {
				results = append(results, internal.SendResult{Error: err})
			} else {
				results = append(results, internal.SendResult{MsgID: msgID})
			}
		}
	}

	if err := flushText(); err != nil {
		results = append(results, internal.SendResult{Error: err})
	}

	return results, nil
}

// appendUniqueUserID 仅在用户 ID 尚不存在时追加它。
func appendUniqueUserID(users []id.UserID, user id.UserID) []id.UserID {
	for _, existing := range users {
		if existing == user {
			return users
		}
	}
	return append(users, user)
}

// reactionMappingID 根据目标、发送者和 emoji 推导表情回应的稳定标识。
// 该哈希是确定性的，因此后续携带相同房间、目标、发送者和 emoji 的
// "移除表情回应" 事件会解析到同一个映射键。
func reactionMappingID(evt *internal.Event, segment internal.Segment) string {
	if segment.ID != "" {
		return segment.ID
	}
	senderID := ""
	if evt.Sender != nil {
		senderID = evt.Sender.ID
	}
	hash := sha256.New()
	for _, value := range []string{evt.RoomID, evt.RefID, senderID, segment.Text} {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	return "reaction:" + hex.EncodeToString(hash.Sum(nil))
}

// sendReaction 先将表情回应映射到目标消息，然后添加或撤销它。
func (m *Matrix) sendReaction(ctx context.Context, roomID string, evt *internal.Event) ([]internal.SendResult, error) {
	if evt.RefID == "" {
		return nil, fmt.Errorf("Reaction Target Empty")
	}
	intent := m.getGhost(evt.Sender, evt.Platform)
	rid := id.RoomID(roomID)
	var results []internal.SendResult
	for _, segment := range evt.Segments {
		if segment.Type != internal.SegReaction || segment.Text == "" {
			continue
		}
		mappingID := reactionMappingID(evt, segment)
		if segment.Extra["remove"] == true {
			target, ok := m.api.FindMapping(evt.Platform, mappingID, "matrix")
			if !ok {
				results = append(results, internal.SendResult{Error: fmt.Errorf("Matrix Reaction Mapping Not Found: %s", mappingID)})
				continue
			}
			if _, err := intent.RedactEvent(ctx, rid, id.EventID(target)); err != nil {
				results = append(results, internal.SendResult{Error: err})
			}
			continue
		}

		target, ok := m.api.FindMapping(evt.Platform, evt.RefID, "matrix")
		if !ok {
			target = evt.RefID
		}
		resp, err := intent.SendReaction(ctx, rid, id.EventID(target), segment.Text)
		if err != nil {
			results = append(results, internal.SendResult{Error: err})
			continue
		}
		results = append(results, internal.SendResult{MsgID: resp.EventID.String(), MappingID: mappingID})
	}
	return results, nil
}

// sendMedia 上传片段媒体并将其作为 matrix 消息发送。
func (m *Matrix) sendMedia(ctx context.Context, intent *appservice.IntentAPI,
	roomID id.RoomID, seg *internal.Segment, relatesTo *event.RelatesTo,
) (string, error) {
	if seg.File == nil || seg.File.URL == "" {
		return "", fmt.Errorf("Media Info Missing")
	}

	mxc, err := m.uploadFromURL(ctx, intent, seg.File.URL, seg.File.MimeType)
	if err != nil {
		return "", err
	}

	content := &event.MessageEventContent{
		Body:     seg.File.Name,
		FileName: seg.File.Name,
		URL:      id.ContentURIString(mxc),
		Info: &event.FileInfo{
			Size:     int(seg.File.Size),
			MimeType: seg.File.MimeType,
			Width:    seg.File.Width,
			Height:   seg.File.Height,
			Duration: seg.File.Duration * 1000,
		},
		RelatesTo: relatesTo,
	}

	switch seg.Type {
	case internal.SegImage:
		content.MsgType = event.MsgImage
	case internal.SegVideo:
		content.MsgType = event.MsgVideo
	case internal.SegAudio:
		content.MsgType = event.MsgAudio
	default:
		content.MsgType = event.MsgFile
	}

	resp, err := intent.SendMessageEvent(ctx, roomID, event.EventMessage, content)
	if err != nil {
		return "", err
	}
	return resp.EventID.String(), nil
}

// sendRedact 为 revoke 事件撤销已映射的 matrix 消息。
func (m *Matrix) sendRedact(ctx context.Context, roomID string, evt *internal.Event) ([]internal.SendResult, error) {
	if evt.RefID == "" {
		return nil, fmt.Errorf("Ref ID Empty")
	}

	targetID, ok := m.api.FindMapping(evt.Platform, evt.RefID, "matrix")
	if !ok {
		return nil, fmt.Errorf("Message Mapping Not Found")
	}

	_, err := m.as.BotIntent().RedactEvent(ctx, id.RoomID(roomID), id.EventID(targetID))
	return nil, err
}

// getGhost 返回镜像事件发送者的 ghost 用户 intent。
func (m *Matrix) getGhost(sender *internal.Sender, platform string) *appservice.IntentAPI {
	if sender == nil {
		return m.as.BotIntent()
	}

	localpart := fmt.Sprintf("%s%s_%s", m.cfg.AppService.Namespace, platform, m.sanitize(sender.ID))
	userID := id.NewUserID(localpart, m.cfg.Domain)
	intent := m.as.Intent(userID)

	cacheKey := "ghost_" + userID.String()
	if _, loaded := m.cache.LoadOrStore(cacheKey, sender.Avatar+sender.Name); !loaded {
		name, avatar := sender.Name, sender.Avatar
		m.serveMu.Lock()
		profileCtx := m.serveCtx
		if profileCtx == nil || profileCtx.Err() != nil || m.serveStop == nil {
			m.serveMu.Unlock()
			m.cache.Delete(cacheKey)
			return intent
		}
		m.serveWG.Add(1)
		m.serveMu.Unlock()
		go func() {
			defer m.serveWG.Done()
			warn := func(message string, err error) {
				if profileCtx.Err() == nil {
					slog.Warn(message, "user_id", userID, "error", err)
				}
			}
			failed := false
			if err := intent.EnsureRegistered(profileCtx); err != nil {
				failed = true
				warn("[Matrix]Ghost Register Failed", err)
			} else if err := intent.SetDisplayName(profileCtx, name); err != nil {
				failed = true
				warn("[Matrix]Ghost Name Update Failed", err)
			}
			if !failed && avatar != "" {
				mxc, err := m.uploadFromURL(profileCtx, intent, avatar, "")
				if err != nil {
					failed = true
					warn("[Matrix]Ghost Avatar Upload Failed", err)
				} else if uri, parseErr := id.ParseContentURI(mxc); parseErr != nil {
					failed = true
					warn("[Matrix]Ghost Avatar URI Invalid", parseErr)
				} else if err = intent.SetAvatarURL(profileCtx, uri); err != nil {
					failed = true
					warn("[Matrix]Ghost Avatar Update Failed", err)
				}
			}
			if failed {
				m.cache.Delete(cacheKey)
			}
		}()
	}

	return intent
}

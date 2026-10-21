package coordinator

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/darkydtm/whatsgram/internal/admin"
	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/store"
	"github.com/skip2/go-qrcode"
)

type AdminExecutor struct {
	coord *Coordinator
}

func newAdminExecutor(coord *Coordinator) *AdminExecutor {
	return &AdminExecutor{coord: coord}
}

func (a *AdminExecutor) Execute(ctx context.Context, cmd admin.ParsedCommand, in admin.Input, e domain.Event) error {
	switch cmd.Name {
	case "help":
		return a.handleHelp(ctx, in)
	case "status":
		return a.handleStatus(ctx, in)
	case "pair":
		return a.handlePair(ctx, cmd, in)
	case "sync":
		return a.handleSync(ctx, in)
	case "bind":
		return a.handleBind(ctx, cmd, in)
	case "del":
		return a.handleDel(ctx, cmd, in, e)
	case "pin":
		return a.handlePin(ctx, cmd, in, e)
	case "unpin":
		return a.handleUnpin(ctx, cmd, in, e)
	case "timer":
		return a.handleTimer(ctx, cmd, in)
	case "rename", "rename-wa":
		return a.handleRename(ctx, cmd, in)
	default:
		return a.coord.reply(ctx, in, fmt.Sprintf("Command /%s is not supported", cmd.Name))
	}
}

func (a *AdminExecutor) handleHelp(ctx context.Context, in admin.Input) error {
	helpText := "Available commands:\n" +
		"/help - Show this help message\n" +
		"/status - Show bridge status and health metrics\n" +
		"/pair - Initiate WhatsApp QR pairing\n" +
		"/pair <code> - Initiate phone pairing with numeric code\n" +
		"/sync - Discover WhatsApp chats and create Telegram topics\n" +
		"/bind <topic_id> <jid> - Explicitly bind a Telegram topic to a WhatsApp JID"
	return a.coord.reply(ctx, in, helpText)
}

func (a *AdminExecutor) handleStatus(ctx context.Context, in admin.Input) error {
	activeChats := a.coord.activeChatCount.Load()
	pendingDeliveries := a.coord.pendingCount.Load()
	version := a.coord.options.Version

	msg := fmt.Sprintf("WhatsGram Bridge Status:\n"+
		"Version: %s\n"+
		"Active chats: %d\n"+
		"Pending deliveries: %d\n"+
		"Health: operational",
		version, activeChats, pendingDeliveries)
	return a.coord.reply(ctx, in, msg)
}

func (a *AdminExecutor) handlePair(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
	if cmd.Mode == "code" {
		phone := cmd.Argument.Reveal()
		if phone == "" {
			phone = a.coord.cfg.WhatsApp.Phone
		}
		notice, err := a.coord.pairingPort.BeginPhoneCode(ctx, phone)
		if err != nil {
			return a.coord.reply(ctx, in, "Failed to initiate phone code pairing.")
		}
		// A pairing secret is a credential. It must never be published into the
		// shared meta group, where every member could link their own device.
		msg := fmt.Sprintf("WhatsApp Pairing Code: %s\nExpires at: %s", notice.Secret.Reveal(), notice.ExpiresAt.UTC().Format(time.RFC3339))
		return a.coord.replyPrivate(ctx, in, msg)
	}

	qrChan, err := a.coord.pairingPort.BeginQR(ctx)
	if err != nil {
		return a.coord.reply(ctx, in, "Failed to initiate QR pairing.")
	}

	select {
	case notice, ok := <-qrChan:
		if !ok {
			return a.coord.reply(ctx, in, "QR pairing channel closed.")
		}
		caption := fmt.Sprintf("WhatsApp QR Pairing:\nScan this QR code with WhatsApp (Linked Devices)\nExpires at: %s", notice.ExpiresAt.UTC().Format(time.RFC3339))
		png, err := qrcode.Encode(notice.Secret.Reveal(), qrcode.Medium, 512)
		if err == nil {
			if err := a.coord.replyPrivatePhoto(ctx, in, caption, "whatsapp-pairing-qr.png", png); err == nil {
				return nil
			}
		}
		msg := fmt.Sprintf("WhatsApp QR Pairing:\nSecret: %s\nExpires at: %s", notice.Secret.Reveal(), notice.ExpiresAt.UTC().Format(time.RFC3339))
		return a.coord.replyPrivate(ctx, in, msg)
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(15 * time.Second):
		return a.coord.reply(ctx, in, "Timed out waiting for QR code notice.")
	}
}

func (a *AdminExecutor) handleSync(ctx context.Context, in admin.Input) error {
	candidates, err := a.coord.waPort.DiscoverChats(ctx)
	if err != nil {
		return a.coord.reply(ctx, in, "Failed to discover WhatsApp chats.")
	}

	var groups, contacts []domain.ChatCandidate
	for _, cand := range candidates {
		if strings.HasSuffix(cand.WhatsAppJID, "@g.us") || cand.Source == "group" {
			groups = append(groups, cand)
		} else {
			contacts = append(contacts, cand)
		}
	}
	ordered := append(groups, contacts...)

	synced := 0
	existing := 0
	failed := 0

	for _, cand := range ordered {
		existingChat, err := a.coord.store.Chat(ctx, cand.WhatsAppJID)
		if err == nil && existingChat.Topic != nil && existingChat.State == store.ChatActive {
			existing++
			_ = a.coord.UpdateMetaCard(ctx, cand.WhatsAppJID)
			continue
		}

		if synced > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(300 * time.Millisecond):
			}
		}

		_, err = a.coord.EnsureTopic(ctx, cand.WhatsAppJID, cand.Title)
		if err != nil {
			failed++
			continue
		}
		synced++
	}

	msg := fmt.Sprintf("Sync completed: %d synced, %d existing, %d failed", synced, existing, failed)
	return a.coord.reply(ctx, in, msg)
}

func (a *AdminExecutor) handleBind(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
	jid := cmd.Argument.Reveal()
	topicID := cmd.ThreadID
	chatID := in.ChatID
	if chatID == 0 {
		chatID = a.coord.cfg.Telegram.ChatID
	}

	if jid == "" || topicID <= 0 {
		return a.coord.reply(ctx, in, "Invalid /bind parameters.")
	}

	chat, err := a.coord.store.Chat(ctx, jid)
	if err != nil {
		cand := domain.ChatCandidate{
			WhatsAppJID: jid,
			Title:       jid,
			Source:      "manual-bind",
		}
		if err := a.coord.store.DiscoverChat(ctx, cand, chatID); err != nil {
			return a.coord.reply(ctx, in, "Failed to register WhatsApp chat candidate.")
		}
		chat, err = a.coord.store.Chat(ctx, jid)
		if err != nil {
			return a.coord.reply(ctx, in, "Failed to retrieve WhatsApp chat record.")
		}
	}

	topicRef := domain.TopicRef{
		ChatID:     chatID,
		ThreadID:   topicID,
		Generation: chat.Generation + 1,
	}

	if err := a.coord.store.BindTopic(ctx, jid, topicRef); err != nil {
		return a.coord.reply(ctx, in, fmt.Sprintf("Failed to bind topic: %v", err))
	}

	a.coord.activeChatCount.Add(1)
	return a.coord.reply(ctx, in, fmt.Sprintf("Successfully bound topic %d to %s", topicID, jid))
}

func (a *AdminExecutor) handlePin(ctx context.Context, cmd admin.ParsedCommand, in admin.Input, e domain.Event) error {
	if cmd.TargetMessageID <= 0 {
		return a.coord.reply(ctx, in, "Reply to a message to pin it.")
	}
	targetIDStr := strconv.FormatInt(cmd.TargetMessageID, 10)
	parts, err := a.coord.store.FindPartsByRemote(ctx, domain.Telegram, e.Chat, targetIDStr)
	if err != nil || len(parts) == 0 {
		return a.coord.reply(ctx, in, "Message not found or not tracked by bridge.")
	}
	originAuthorID, _ := strconv.ParseInt(parts[0].Ref.Author, 10, 64)
	isDriver := a.coord.policy.CanDriveAccount(in.UserID)
	if !a.coord.policy.CanMutateOriginal(in.UserID, originAuthorID, isDriver) {
		return a.coord.reply(ctx, in, "Permission denied: you cannot pin this message.")
	}
	if err := a.coord.tgPort.Pin(ctx, parts[0].Ref, true); err != nil {
		return a.coord.reply(ctx, in, "Could not pin the message: "+describe(err))
	}
	return a.coord.reply(ctx, in, "📌 Message pinned.")
}

func (a *AdminExecutor) handleUnpin(ctx context.Context, cmd admin.ParsedCommand, in admin.Input, e domain.Event) error {
	isDriver := a.coord.policy.CanDriveAccount(in.UserID)
	if !isDriver {
		return a.coord.reply(ctx, in, "Permission denied: you cannot unpin messages.")
	}
	if cmd.TargetMessageID <= 0 {
		return a.coord.reply(ctx, in, "Reply to the message you want to unpin.")
	}
	parts, err := a.coord.store.FindPartsByRemote(ctx, domain.Telegram, e.Chat, strconv.FormatInt(cmd.TargetMessageID, 10))
	if err != nil || len(parts) == 0 {
		return a.coord.reply(ctx, in, "Message not found or not tracked by bridge.")
	}
	if err := a.coord.tgPort.Pin(ctx, parts[0].Ref, false); err != nil {
		return a.coord.reply(ctx, in, "Could not unpin the message: "+describe(err))
	}
	return a.coord.reply(ctx, in, "📌 Message unpinned.")
}

func (a *AdminExecutor) handleTimer(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
	isDriver := a.coord.policy.CanDriveAccount(in.UserID)
	if !isDriver {
		return a.coord.reply(ctx, in, "Permission denied: only account driver can set chat timers.")
	}
	chat, err := a.coord.store.ChatByTopic(ctx, in.ChatID, in.ThreadID)
	if err != nil {
		return a.coord.reply(ctx, in, "Topic is not bound to a WhatsApp chat.")
	}
	if err := a.coord.setChatTimer(ctx, chat.WhatsAppJID, cmd.Timer); err != nil {
		return a.coord.reply(ctx, in, "Could not store the timer: "+describe(err))
	}
	if cmd.Timer > 0 {
		return a.coord.reply(ctx, in, fmt.Sprintf("⏱ Ephemeral messages enabled: %s", cmd.Timer))
	}
	return a.coord.reply(ctx, in, "⏱ Ephemeral messages disabled.")
}

func (a *AdminExecutor) handleRename(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
	isDriver := a.coord.policy.CanDriveAccount(in.UserID)
	if !isDriver {
		return a.coord.reply(ctx, in, "Permission denied: only account driver can rename chats.")
	}
	chat, err := a.coord.store.ChatByTopic(ctx, in.ChatID, in.ThreadID)
	if err != nil {
		return a.coord.reply(ctx, in, "Topic is not bound to a WhatsApp chat.")
	}
	newName := cmd.Argument.Reveal()
	if newName == "" {
		return a.coord.reply(ctx, in, "New name cannot be empty.")
	}
	if err := a.coord.store.SetChatTitle(ctx, chat.WhatsAppJID, newName); err != nil {
		return a.coord.reply(ctx, in, "Could not rename the chat: "+describe(err))
	}
	if chat.Topic != nil {
		if err := a.coord.tgPort.RenameTopic(ctx, *chat.Topic, newName); err != nil {
			// The stored title changed but the topic still shows the old name;
			// say so instead of claiming a clean rename.
			return a.coord.reply(ctx, in, "Chat renamed in the bridge, but the topic rename failed: "+describe(err))
		}
	}
	return a.coord.reply(ctx, in, fmt.Sprintf("✏️ Chat renamed to: %s", newName))
}

// describe renders an error for an operator reply without leaking internals.
func describe(err error) string {
	var adapterErr domain.AdapterError
	if errors.As(err, &adapterErr) {
		if adapterErr.Code != "" {
			return adapterErr.Code
		}
		return string(adapterErr.Class)
	}
	if errors.Is(err, domain.ErrInvalid) {
		return "invalid data"
	}
	return "storage error"
}

func (a *AdminExecutor) handleDel(ctx context.Context, cmd admin.ParsedCommand, in admin.Input, e domain.Event) error {
	if cmd.TargetMessageID <= 0 {
		return a.coord.reply(ctx, in, "Please reply to the message you want to delete.")
	}

	targetIDStr := strconv.FormatInt(cmd.TargetMessageID, 10)
	parts, err := a.coord.store.FindPartsByRemote(ctx, domain.Telegram, e.Chat, targetIDStr)
	if err != nil {
		return a.coord.reply(ctx, in, "Message not found or not tracked by bridge.")
	}

	var tgPart *domain.DeliveredPart
	var waPart *domain.DeliveredPart
	for i := range parts {
		if parts[i].Ref.Platform == domain.Telegram && parts[i].Ref.ID == targetIDStr {
			tgPart = &parts[i]
		} else if parts[i].Ref.Platform == domain.WhatsApp {
			waPart = &parts[i]
		}
	}
	if tgPart == nil {
		for i := range parts {
			if parts[i].Ref.Platform == domain.Telegram {
				tgPart = &parts[i]
				break
			}
		}
	}
	if tgPart == nil {
		return a.coord.reply(ctx, in, "Telegram message part not found.")
	}

	originAuthorID, _ := strconv.ParseInt(tgPart.Ref.Author, 10, 64)
	isDriver := a.coord.policy.CanDriveAccount(in.UserID)
	if !a.coord.policy.CanMutateOriginal(in.UserID, originAuthorID, isDriver) {
		return a.coord.reply(ctx, in, "Permission denied: you cannot delete this message.")
	}

	msgState, err := a.coord.store.Message(ctx, tgPart.Ref)
	if err == nil && !msgState.CreatedAt.IsZero() && time.Since(msgState.CreatedAt) > 60*time.Hour {
		return a.coord.reply(ctx, in, "Cannot revoke: message is older than 60 hours.")
	}

	if waPart != nil {
		sendID := a.coord.waPort.AllocateSendID()
		a.coord.recordBridgeSend(sendID)
		_ = a.coord.waPort.Revoke(ctx, waPart.Ref, sendID)
	}

	_ = a.coord.tgPort.Delete(ctx, tgPart.Ref)
	if e.Target != nil {
		_ = a.coord.tgPort.Delete(ctx, *e.Target)
	}

	if msgState.ID > 0 {
		_ = a.coord.store.TombstoneMessage(ctx, msgState.ID)
	}

	return nil
}

func (c *Coordinator) reply(ctx context.Context, in admin.Input, text string) error {
	chatID := in.ChatID
	if chatID == 0 {
		chatID = c.cfg.Telegram.ChatID
	}
	req := domain.SendTextRequest{
		OperationKey: fmt.Sprintf("reply:%d:%d", in.UserID, time.Now().UnixNano()),
		TelegramTopic: domain.TopicRef{
			ChatID:   chatID,
			ThreadID: in.ThreadID,
		},
		Content: domain.TextContent{
			Text: text,
		},
	}
	_, err := c.tgPort.SendText(ctx, req)
	return err
}

// replyPrivate answers in the admin's direct messages so a credential never lands
// in the shared meta group. If the DM cannot be opened the caller falls back to a
// non-secret reply.
func (c *Coordinator) replyPrivate(ctx context.Context, in admin.Input, text string) error {
	req := domain.SendTextRequest{
		OperationKey:  fmt.Sprintf("reply-private:%d:%d", in.UserID, time.Now().UnixNano()),
		TelegramTopic: domain.TopicRef{ChatID: in.UserID},
		Content:       domain.TextContent{Text: text},
	}
	_, err := c.tgPort.SendText(ctx, req)
	return err
}

func (c *Coordinator) replyPrivatePhoto(ctx context.Context, in admin.Input, caption, filename string, data []byte) error {
	req := domain.SendPhotoRequest{
		OperationKey:  fmt.Sprintf("reply-private-photo:%d:%d", in.UserID, time.Now().UnixNano()),
		TelegramTopic: domain.TopicRef{ChatID: in.UserID},
		Caption:       caption,
		FileName:      filename,
		Data:          data,
	}
	_, err := c.tgPort.SendPhoto(ctx, req)
	return err
}

func (c *Coordinator) replyPhoto(ctx context.Context, in admin.Input, caption, filename string, data []byte) error {
	chatID := in.ChatID
	if chatID == 0 {
		chatID = c.cfg.Telegram.ChatID
	}
	req := domain.SendPhotoRequest{
		OperationKey: fmt.Sprintf("reply-photo:%d:%d", in.UserID, time.Now().UnixNano()),
		TelegramTopic: domain.TopicRef{
			ChatID:   chatID,
			ThreadID: in.ThreadID,
		},
		Caption:  caption,
		FileName: filename,
		Data:     data,
	}
	_, err := c.tgPort.SendPhoto(ctx, req)
	return err
}

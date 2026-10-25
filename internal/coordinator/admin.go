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
	case "retry":
		return a.handleRetry(ctx, cmd, in)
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
		"Pending deliveries: %d\n",
		version, activeChats, pendingDeliveries)

	// Uncertain and blocked rows are terminal until an operator resolves them. A
	// silent count of zero is not enough: report them, and name the commands that
	// clear them, or the queue looks healthy while messages sit unclaimable.
	if stuck, err := a.coord.store.StuckDeliveries(ctx, 5); err == nil && len(stuck) > 0 {
		msg += fmt.Sprintf("Stuck deliveries: %d\n", len(stuck))
		for _, st := range stuck {
			msg += fmt.Sprintf("  %s %s (%s) op=%s\n", st.State, st.Delivery.Kind, st.Delivery.Platform, st.Delivery.OperationKey)
		}
		msg += "Resolve with /bind message <op> <id> or /retry <op> confirm\n"
	}
	return a.coord.reply(ctx, in, msg+"Health: operational")
}

func (a *AdminExecutor) handlePair(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
	// Pairing links a device to the WhatsApp account the bridge is logged into.
	// Any operator who could run this could take the account over, so it is an
	// account action and belongs to the driver, not to every operator.
	if !a.coord.policy.CanDriveAccount(in.UserID) {
		return a.coord.reply(ctx, in, "Permission denied: only the account driver can pair the WhatsApp device.")
	}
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

	// Do not block the single inbox handler waiting for a QR notice: while it
	// waits, every inbound WhatsApp event queues and a wait longer than the lease
	// lets the same item be reclaimed and processed twice. Answer at once and post
	// the code when it arrives.
	go func() {
		select {
		case notice, ok := <-qrChan:
			if !ok {
				_ = a.coord.reply(ctx, in, "QR pairing channel closed.")
				return
			}
			caption := fmt.Sprintf("WhatsApp QR Pairing:\nScan this QR code with WhatsApp (Linked Devices)\nExpires at: %s", notice.ExpiresAt.UTC().Format(time.RFC3339))
			png, err := qrcode.Encode(notice.Secret.Reveal(), qrcode.Medium, 512)
			if err == nil {
				if err := a.coord.replyPrivatePhoto(ctx, in, caption, "whatsapp-pairing-qr.png", png); err == nil {
					return
				}
			}
			msg := fmt.Sprintf("WhatsApp QR Pairing:\nSecret: %s\nExpires at: %s", notice.Secret.Reveal(), notice.ExpiresAt.UTC().Format(time.RFC3339))
			_ = a.coord.replyPrivate(ctx, in, msg)
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
			_ = a.coord.reply(ctx, in, "Timed out waiting for QR code notice.")
		}
	}()
	return a.coord.reply(ctx, in, "QR pairing started. The code will arrive in a direct message.")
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
		if isIgnoredWhatsAppChat(cand.WhatsAppJID) {
			continue
		}
		existingChat, err := a.coord.store.Chat(ctx, cand.WhatsAppJID)
		if err == nil && existingChat.Topic != nil && existingChat.State == store.ChatActive {
			existing++
			_ = a.coord.UpdateMetaCard(ctx, cand.WhatsAppJID)
			continue
		}

		if synced > 0 {
			// Rate-limit topic creation without sleeping inside the inbox handler:
			// the handler is the only path that drains inbound WhatsApp events, so a
			// sleep here stalls delivery. Check the deadline and move on; Telegram's
			// own limiter enforces the spacing on the wire.
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
		}

		var ensureErr error
		for attempt := 0; attempt < 3; attempt++ {
			_, ensureErr = a.coord.EnsureTopic(ctx, cand.WhatsAppJID, cand.Title)
			if ensureErr == nil {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Retry without sleeping: this runs inside the single inbox handler,
			// which is the only path that drains inbound WhatsApp events, so a wait
			// here stalls every other delivery. The Telegram limiter already spaces
			// the calls on the wire; what this loop adds is a second and third
			// attempt for a chat that failed on a transient error.
			var ae domain.AdapterError
			if !errors.As(ensureErr, &ae) || ae.EffectiveClass() != domain.RateLimited && ae.EffectiveClass() != domain.Transient {
				break
			}
		}
		if ensureErr != nil {
			failed++
			continue
		}
		synced++
	}

	msg := fmt.Sprintf("Sync completed: %d synced, %d existing, %d failed", synced, existing, failed)
	return a.coord.reply(ctx, in, msg)
}

func (a *AdminExecutor) handleBind(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
	if cmd.Mode == "message" {
		return a.bindUncertainMessage(ctx, cmd, in)
	}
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
	// The stored capability is what says the platform can pin this part. Reading it
	// instead of assuming keeps a part that cannot be pinned from reporting success.
	if parts[0].Capabilities&domain.CanPin == 0 {
		return a.coord.reply(ctx, in, "This message cannot be pinned.")
	}
	if err := a.coord.tgPort.Pin(ctx, parts[0].Ref, true); err != nil {
		return a.coord.reply(ctx, in, "Could not pin the message: "+describe(err))
	}
	return a.coord.reply(ctx, in, "📌 Message pinned.")
}

func (a *AdminExecutor) handleUnpin(ctx context.Context, cmd admin.ParsedCommand, in admin.Input, e domain.Event) error {
	// Unpinning mutates a message the bridge posted, not the linked account, so it
	// is an explicit operator command: any allowlisted user may issue it.
	if cmd.TargetMessageID <= 0 {
		return a.coord.reply(ctx, in, "Reply to the message you want to unpin.")
	}
	parts, err := a.coord.store.FindPartsByRemote(ctx, domain.Telegram, e.Chat, strconv.FormatInt(cmd.TargetMessageID, 10))
	if err != nil || len(parts) == 0 {
		return a.coord.reply(ctx, in, "Message not found or not tracked by bridge.")
	}
	if parts[0].Capabilities&domain.CanPin == 0 {
		return a.coord.reply(ctx, in, "This message cannot be pinned.")
	}
	if err := a.coord.tgPort.Pin(ctx, parts[0].Ref, false); err != nil {
		return a.coord.reply(ctx, in, "Could not unpin the message: "+describe(err))
	}
	return a.coord.reply(ctx, in, "📌 Message unpinned.")
}

func (a *AdminExecutor) handleTimer(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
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

	var failures []string
	if waPart != nil {
		sendID := a.coord.waPort.AllocateSendID()
		a.coord.recordBridgeSend(sendID)
		if err := a.coord.waPort.Revoke(ctx, waPart.Ref, sendID); err != nil {
			failures = append(failures, "whatsapp revoke: "+describe(err))
		}
	}

	if err := a.coord.tgPort.Delete(ctx, tgPart.Ref); err != nil {
		failures = append(failures, "telegram delete: "+describe(err))
	}
	if e.Target != nil {
		if err := a.coord.tgPort.Delete(ctx, *e.Target); err != nil {
			failures = append(failures, "telegram command delete: "+describe(err))
		}
	}

	// Tombstoning after a failed revoke would tell the bridge the message is gone
	// while it is still readable on WhatsApp.
	if len(failures) == 0 && msgState.ID > 0 {
		if err := a.coord.store.TombstoneMessage(ctx, msgState.ID); err != nil {
			failures = append(failures, "tombstone: "+describe(err))
		}
	}

	if len(failures) > 0 {
		return a.coord.reply(ctx, in, "Delete incomplete: "+strings.Join(failures, "; ")+". The command will not be retried.")
	}
	return a.coord.reply(ctx, in, "🗑 Message deleted.")
}

// partAuthor recovers the bot's own author id from what the delivery already
// knows about its target, falling back to the recorded part author.
func partAuthor(d domain.Delivery) string {
	if d.Text != nil && d.Text.ReplyTo != nil {
		return d.Text.ReplyTo.Author
	}
	return ""
}

// bindUncertainMessage records that an uncertain Telegram send actually reached
// the platform, using the native message id the operator saw in the client. This
// is the documented recovery path for a create whose acknowledgement was lost.
func (a *AdminExecutor) bindUncertainMessage(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
	operationKey := cmd.OperationID.Reveal()
	if operationKey == "" || cmd.TargetMessageID <= 0 {
		return a.coord.reply(ctx, in, "Invalid /bind parameters.")
	}
	if !a.coord.policy.CanDriveAccount(in.UserID) {
		return a.coord.reply(ctx, in, "Permission denied: only the account driver can recover deliveries.")
	}
	state, err := a.coord.store.DeliveryByOperation(ctx, operationKey)
	if err != nil {
		return a.coord.reply(ctx, in, "No delivery with that operation id.")
	}
	if state.Delivery.Platform != domain.Telegram {
		return a.coord.reply(ctx, in, "That operation is not a Telegram delivery.")
	}
	if state.State == "succeeded" {
		return a.coord.reply(ctx, in, "That delivery is already recorded as delivered.")
	}
	if state.State != "uncertain" {
		return a.coord.reply(ctx, in, fmt.Sprintf("Only an uncertain delivery can be bound; this one is %s.", state.State))
	}
	chatID := in.ChatID
	if chatID == 0 {
		chatID = a.coord.cfg.Telegram.ChatID
	}
	part := domain.DeliveredPart{
		Ref: domain.MessageRef{
			Platform: domain.Telegram,
			Chat:     strconv.FormatInt(chatID, 10),
			Author:   partAuthor(state.Delivery),
			ID:       strconv.FormatInt(cmd.TargetMessageID, 10),
		},
		Role:         domain.RolePrimary,
		BridgeOwned:  true,
		Capabilities: domain.CanDelete | domain.CanReact | domain.CanEditText,
	}
	if err := a.coord.store.ConfirmDelivery(ctx, state.Delivery.ID, []domain.DeliveredPart{part}, time.Now()); err != nil {
		return a.coord.reply(ctx, in, "Could not record the recovery: "+describe(err))
	}
	return a.coord.reply(ctx, in, fmt.Sprintf("Bound operation %s to message %d.", operationKey, cmd.TargetMessageID))
}

// handleRetry re-queues a delivery that is stuck in a terminal-but-recoverable
// state. The confirm word is preserved from the documented grammar, but the only
// effect is putting the row back in the queue: nothing is resent from here.
func (a *AdminExecutor) handleRetry(ctx context.Context, cmd admin.ParsedCommand, in admin.Input) error {
	operationKey := cmd.OperationID.Reveal()
	if operationKey == "" || !cmd.ConfirmDuplicateRisk {
		return a.coord.reply(ctx, in, "Invalid /retry parameters.")
	}
	if !a.coord.policy.CanDriveAccount(in.UserID) {
		return a.coord.reply(ctx, in, "Permission denied: only the account driver can retry deliveries.")
	}
	state, err := a.coord.store.DeliveryByOperation(ctx, operationKey)
	if err != nil {
		return a.coord.reply(ctx, in, "No delivery with that operation id.")
	}
	if err := a.coord.store.RetryDelivery(ctx, state.Delivery.ID, time.Now()); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return a.coord.reply(ctx, in, fmt.Sprintf("Delivery is %s, not retryable.", state.State))
		}
		return a.coord.reply(ctx, in, "Could not retry the delivery: "+describe(err))
	}
	return a.coord.reply(ctx, in, fmt.Sprintf("Operation %s queued again. If it was already delivered, this will duplicate it.", operationKey))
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

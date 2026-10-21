package coordinator

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/media"
	"github.com/darkydtm/whatsgram/internal/store"
)

type Store interface {
	ClaimInbox(ctx context.Context, now time.Time, ttl time.Duration) (domain.Event, string, error)
	PlanEvent(ctx context.Context, e domain.Event, token string, deliveries []domain.Delivery, now time.Time) error
	ClaimDelivery(ctx context.Context, now time.Time, ttl time.Duration) (domain.Delivery, error)
	BeginSend(ctx context.Context, id int64, token string, now time.Time) error
	CompleteDelivery(ctx context.Context, id int64, token string, c domain.Completion, now time.Time) error
	FailDelivery(ctx context.Context, id int64, token string, decision domain.RecoveryDecision, now time.Time) error
	RecoverExpiredLeases(ctx context.Context, now time.Time) error
	FindParts(ctx context.Context, ref domain.MessageRef) ([]domain.DeliveredPart, error)
	Part(ctx context.Context, ref domain.MessageRef) (domain.DeliveredPart, error)
	DiscoverChat(ctx context.Context, candidate domain.ChatCandidate, telegramChatID int64) error
	BindTopic(ctx context.Context, waJID string, topic domain.TopicRef) error
	Chat(ctx context.Context, waJID string) (store.Chat, error)
	ChatByID(ctx context.Context, id int64) (store.Chat, error)
	ChatByTopic(ctx context.Context, telegramChatID, threadID int64) (store.Chat, error)
	QuarantineInbox(ctx context.Context, id int64, token string, now time.Time) error
	DeferInbox(ctx context.Context, id int64, token string, availableAt, now time.Time) error
	CompleteInbox(ctx context.Context, id int64, token string, now time.Time) error
	MatchEcho(ctx context.Context, echo store.Echo) (bool, error)
	Message(ctx context.Context, ref domain.MessageRef) (store.MessageState, error)
	FindPartsByRemote(ctx context.Context, platform domain.Platform, chat, id string) ([]domain.DeliveredPart, error)
	TombstoneMessage(ctx context.Context, messageID int64) error
	PlanEventWithTimers(ctx context.Context, e domain.Event, token string, deliveries []domain.Delivery, timers []store.TimerSpec, now time.Time) error
	ClaimTimer(ctx context.Context, now time.Time, ttl time.Duration) (store.Timer, error)
	CompleteTimer(ctx context.Context, id int64, token string, deliveries []domain.Delivery, now time.Time) error
	SetChatTitle(ctx context.Context, waJID string, title string) error
	SetChatTimer(ctx context.Context, waJID string, d time.Duration) error
	GetChatTimer(ctx context.Context, waJID string) (time.Duration, error)
	SetMetaMessageID(ctx context.Context, waJID string, msgID int, isPhoto bool) error
	GetMetaMessageID(ctx context.Context, waJID string) (int, bool, error)
	DeliveryByOperation(ctx context.Context, operationKey string) (store.DeliveryState, error)
	ConfirmDelivery(ctx context.Context, id int64, parts []domain.DeliveredPart, now time.Time) error
	RetryDelivery(ctx context.Context, id int64, now time.Time) error
	StuckDeliveries(ctx context.Context, limit int) ([]store.DeliveryState, error)
}

type Options struct {
	LeaseDuration time.Duration
	PollInterval  time.Duration
	Version       string
	// Transcoder converts media between the Telegram and WhatsApp formats. Nil
	// means bytes are forwarded as-is, which is what happens when ffmpeg is
	// unavailable: a voice note still arrives, just in the source codec.
	Transcoder MediaTranscoder
	// Logger records the failures that have no other channel. Nil discards them,
	// which is what tests want.
	Logger *slog.Logger
}

// WithLogger supplies the logger the coordinator writes operational warnings to.
func WithLogger(l *slog.Logger) Option {
	return func(o *Options) { o.Logger = l }
}

// MediaTranscoder is the subset of media.Pipeline the coordinator needs. Both
// directions are separate calls because the target containers differ: Telegram
// wants OGG Opus voice, WhatsApp wants OGG Opus PTT with its own framing.
type MediaTranscoder interface {
	ProcessVoiceWAToTG(ctx context.Context, src io.Reader, size int64) (*media.MediaFile, error)
	ProcessVoiceTGToWA(ctx context.Context, src io.Reader, size int64) (*media.MediaFile, error)
	ProcessVideo(ctx context.Context, src io.Reader, size int64, isVideoNote bool) (*media.MediaFile, error)
}

type Option func(*Options)

func WithTranscoder(t MediaTranscoder) Option {
	return func(o *Options) {
		if t != nil {
			o.Transcoder = t
		}
	}
}

func WithLeaseDuration(d time.Duration) Option {
	return func(o *Options) {
		if d > 0 {
			o.LeaseDuration = d
		}
	}
}

func WithPollInterval(d time.Duration) Option {
	return func(o *Options) {
		if d > 0 {
			o.PollInterval = d
		}
	}
}

func WithVersion(v string) Option {
	return func(o *Options) {
		if v != "" {
			o.Version = v
		}
	}
}

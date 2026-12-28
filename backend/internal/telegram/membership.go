package telegram

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"
)

type Membership struct {
	Token           string
	Transport       http.RoundTripper
	TestChatIDs     map[int64]bool
	OnLookupFailure func(context.Context, int64)
}

var unavailable = errors.New("chat membership unavailable")

type user struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

type member struct {
	User     user   `json:"user"`
	Status   string `json:"status"`
	IsMember *bool  `json:"is_member"`
	CanPin   bool   `json:"can_pin_messages"`
	CanSend  *bool  `json:"can_send_messages"`
}

func (m member) present() (bool, error) {
	switch m.Status {
	case "creator", "administrator", "member":
		return true, nil
	case "restricted":
		if m.IsMember != nil {
			return *m.IsMember, nil
		}
	case "left", "kicked":
		return false, nil
	}
	return false, unavailable
}

func (m member) canSendIn(group chat) bool {
	if m.Status == "member" && m.CanSend == nil {
		return group.Permissions.CanSend
	}
	return m.canSend()
}

func (m member) canSend() bool {
	// Group administrators can send by default. can_send_messages is
	// normally only present for restricted members.
	if m.Status == "administrator" {
		return m.CanSend == nil || *m.CanSend
	}
	present, err := m.present()
	return err == nil && present && m.CanSend != nil && *m.CanSend
}

func (m member) canDeliver() bool {
	return m.Status == "administrator" && m.CanPin && m.canSend()
}

func (m Membership) lookup(ctx context.Context, chatID, userID int64) (member, error) {
	var result member
	form := url.Values{"chat_id": {decimal(chatID)}, "user_id": {decimal(userID)}}
	if m.call(ctx, "getChatMember", form, &result, 4*time.Second) == nil && result.User.ID == userID {
		if _, err := result.present(); err == nil {
			return result, nil
		}
	}
	if m.OnLookupFailure != nil {
		m.OnLookupFailure(ctx, chatID)
	}
	return member{}, unavailable
}

func (m Membership) IsMember(ctx context.Context, chatID, userID int64) (bool, error) {
	result, err := m.lookup(ctx, chatID, userID)
	if err != nil {
		return false, err
	}
	return result.present()
}

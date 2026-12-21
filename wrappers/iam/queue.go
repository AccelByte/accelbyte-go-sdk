// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	iamsvc "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
	models "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2/models"
)

// QueueUpdate reports login-queue progress to the OnQueueUpdate callback: once when the
// ticket is issued and again after every poll.
type QueueUpdate struct {
	Position        int           // 0 = the ticket is ready to be exchanged
	EstimatedWait   time.Duration // 0 if unknown
	ReconnectExpiry time.Time     // zero if unknown
}

const (
	// ticketGrantType exchanges a ready login-queue ticket for a token (POST /iam/v4/oauth/token).
	ticketGrantType = "urn:ietf:params:oauth:grant-type:login_queue_ticket"

	defaultQueuePoll = 5 * time.Second
	minQueuePoll     = time.Second
)

// TicketStatus is the state of a login-queue ticket as returned by RefreshTicket.
type TicketStatus struct {
	Position                      int32 `json:"position"`
	EstimatedWaitingTimeInSeconds int32 `json:"estimatedWaitingTimeInSeconds"`
	PlayerPollingTimeInSeconds    int32 `json:"playerPollingTimeInSeconds"`
	ReconnectExpiredAt            int64 `json:"reconnectExpiredAt"`
}

// queueAPI is the login-queue ticket API. Both calls authenticate with the ticket id
// itself (Authorization: Bearer <ticketID>, spec ticketAuth), never with the session token.
type queueAPI interface {
	RefreshTicket(ctx context.Context, namespace, ticketID string) (*TicketStatus, error)
	CancelTicket(ctx context.Context, namespace, ticketID string) error
}

func updateFromTicket(t *models.OauthmodelLoginQueueTicketResponse) QueueUpdate {
	return newUpdate(t.Position, t.EstimatedWaitingTimeInSeconds, t.ReconnectExpiredAt)
}

func updateFromStatus(s *TicketStatus) QueueUpdate {
	return newUpdate(s.Position, s.EstimatedWaitingTimeInSeconds, s.ReconnectExpiredAt)
}

func newUpdate(position, estSecs int32, reconnectAt int64) QueueUpdate {
	u := QueueUpdate{Position: int(position), EstimatedWait: time.Duration(estSecs) * time.Second}
	if reconnectAt > 0 {
		u.ReconnectExpiry = time.Unix(reconnectAt, 0)
	}
	return u
}

// waitInQueue is the 202 path of a login (Porting §10 "Login queue"): poll the ticket until
// its position reaches 0, then exchange it for a token with the login_queue_ticket grant.
// The exchange may itself answer 202 with a new ticket, in which case waiting continues.
// onQueueUpdate (optional) sees every position change. Cancelling ctx cancels the ticket
// (DELETE, bounded and detached from ctx) and returns ctx's error.
func (o *OAuth2Wrapper) waitInQueue(ctx context.Context, ticket *models.OauthmodelLoginQueueTicketResponse) (*accelbyte.TokenData, error) {
	ns := o.namespace()
	for {
		id := ticket.Ticket
		if id == "" {
			return nil, ErrLoginQueue
		}
		o.notifyQueue(updateFromTicket(ticket))
		poll := pollInterval(ticket.PlayerPollingTimeInSeconds)

		pos := ticket.Position
		for pos > 0 {
			if err := o.sleepFn(ctx, poll); err != nil {
				return nil, o.abandonTicket(ctx, ns, id, err)
			}
			st, err := o.queue.RefreshTicket(ctx, ns, id)
			if err != nil {
				if ctx.Err() != nil {
					return nil, o.abandonTicket(ctx, ns, id, ctx.Err())
				}
				return nil, err
			}
			o.notifyQueue(updateFromStatus(st))
			pos = st.Position
			if st.PlayerPollingTimeInSeconds > 0 {
				poll = pollInterval(st.PlayerPollingTimeInSeconds)
			}
		}

		ticketID := id
		res, err := o.api.GrantToken(ctx, &iamsvc.Oauth2GrantTokenRequest{
			GrantType: ticketGrantType, LoginQueueTicket: &ticketID,
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, o.abandonTicket(ctx, ns, id, ctx.Err())
			}
			return nil, err
		}
		if res.OK != nil && !blankToken(res.OK.AccessToken) {
			return mapTokenWithCookie(res.OK), nil
		}
		next := res.Accepted
		if next == nil {
			return nil, ErrLoginQueue
		}
		ticket = next
	}
}

// abandonTicket cancels the ticket after the wait was interrupted and returns cause.
// Cancel errors are logged only: the ticket expires on its own.
func (o *OAuth2Wrapper) abandonTicket(ctx context.Context, ns, ticketID string, cause error) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serverCallTimeout)
	defer cancel()
	if err := o.queue.CancelTicket(cctx, ns, ticketID); err != nil {
		o.warn("iam: cancelling login queue ticket failed", err)
	}
	return cause
}

func (o *OAuth2Wrapper) notifyQueue(u QueueUpdate) {
	if o.onQueue == nil {
		return
	}
	defer func() { _ = recover() }() // a callback panic must not abort the login
	o.onQueue(u)
}

func (o *OAuth2Wrapper) sleepFn(ctx context.Context, d time.Duration) error {
	if o.sleep != nil {
		return o.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// namespace returns the namespace the queue ticket belongs to: the configured namespace.
func (o *OAuth2Wrapper) namespace() string {
	if o.nsFn != nil {
		return o.nsFn()
	}
	return ""
}

func pollInterval(secs int32) time.Duration {
	if secs <= 0 {
		return defaultQueuePoll
	}
	if d := time.Duration(secs) * time.Second; d > minQueuePoll {
		return d
	}
	return minQueuePoll
}

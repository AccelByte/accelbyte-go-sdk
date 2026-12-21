// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"

	iamsvc "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
	lqsvc "github.com/AccelByte/accelbyte-go-sdk/services/loginqueue/v2"
)

// sdkAPI is the production oauth2API: every call delegates to the generated Oauth2Resource
// (canonical operations; the login operations return the 200/202 union).
//
// It also implements queueAPI over the generated loginqueue QueueResource.
type sdkAPI struct {
	svc   *iamsvc.Oauth2Resource
	queue *lqsvc.QueueResource
}

func (a *sdkAPI) GrantToken(ctx context.Context, in *iamsvc.Oauth2GrantTokenRequest) (*iamsvc.Oauth2GrantTokenResult, error) {
	return a.svc.GrantToken(ctx, in)
}

func (a *sdkAPI) GrantByPlatform(ctx context.Context, in *iamsvc.Oauth2GrantByPlatformRequest) (*iamsvc.Oauth2GrantByPlatformResult, error) {
	return a.svc.GrantByPlatform(ctx, in)
}

func (a *sdkAPI) Logout(ctx context.Context, in *iamsvc.Oauth2LogoutRequest) error {
	return a.svc.Logout(ctx, in)
}

func (a *sdkAPI) RevokeToken(ctx context.Context, in *iamsvc.Oauth2RevokeTokenRequest) error {
	return a.svc.RevokeToken(ctx, in)
}

func (a *sdkAPI) GenerateTokenForHeadlessAccount(ctx context.Context, in *iamsvc.Oauth2GenerateTokenForHeadlessAccountRequest) (*iamsvc.Oauth2GenerateTokenForHeadlessAccountResult, error) {
	return a.svc.GenerateTokenForHeadlessAccount(ctx, in)
}

func (a *sdkAPI) VerifyMfaCode(ctx context.Context, in *iamsvc.Oauth2VerifyMfaCodeRequest) (*iamsvc.Oauth2VerifyMfaCodeResult, error) {
	return a.svc.VerifyMfaCode(ctx, in)
}

func (a *sdkAPI) AuthenticateWithLink(ctx context.Context, in *iamsvc.Oauth2AuthenticateWithLinkRequest) (*iamsvc.Oauth2AuthenticateWithLinkResult, error) {
	return a.svc.AuthenticateWithLink(ctx, in)
}

func (a *sdkAPI) LoginSimultaneous(ctx context.Context, in *iamsvc.Oauth2LoginSimultaneousRequest) (*iamsvc.Oauth2LoginSimultaneousResult, error) {
	return a.svc.LoginSimultaneous(ctx, in)
}

func (a *sdkAPI) ExchangeToken(ctx context.Context, in *iamsvc.Oauth2ExchangeTokenRequest) (*iamsvc.Oauth2ExchangeTokenResult, error) {
	return a.svc.ExchangeToken(ctx, in)
}

// RefreshTicket and CancelTicket call the generated loginqueue QueueResource, which sends the
// ticket id as the bearer (spec ticketAuth) and never the session token.
func (a *sdkAPI) RefreshTicket(ctx context.Context, namespace, ticketID string) (*TicketStatus, error) {
	r, err := a.queue.RefreshTicket(ctx, &lqsvc.QueueRefreshTicketRequest{TicketID: ticketID, Namespace: namespace})
	if err != nil {
		return nil, err
	}
	return &TicketStatus{
		Position:                      r.Position,
		EstimatedWaitingTimeInSeconds: r.EstimatedWaitingTimeInSeconds,
		PlayerPollingTimeInSeconds:    r.PlayerPollingTimeInSeconds,
		ReconnectExpiredAt:            r.ReconnectExpiredAt,
	}, nil
}

func (a *sdkAPI) CancelTicket(ctx context.Context, namespace, ticketID string) error {
	return a.queue.CancelTicket(ctx, &lqsvc.QueueCancelTicketRequest{TicketID: ticketID, Namespace: namespace})
}

var (
	_ oauth2API = (*sdkAPI)(nil)
	_ queueAPI  = (*sdkAPI)(nil)
)

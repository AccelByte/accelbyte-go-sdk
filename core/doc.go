// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package accelbyte is the core of the AccelByte Go SDK v2.
//
// It defines the public interfaces (HttpClient, CredentialManager, Logger,
// Cache, Scheduler, HttpRetry, ...), the Client type and its functional
// options. Richer implementations of the interfaces live in the log, cache,
// scheduler, http, auth and ws sub-packages and are passed in via With*
// options:
//
//	client := accelbyte.NewClient(
//		accelbyte.WithBaseURL("https://demo.accelbyte.io"),
//		accelbyte.WithClientID("cid"),
//		accelbyte.WithLogger(log.NewConsoleLogger()),
//	)
//
// Service clients are constructed from a *Client, e.g. iam.New(client).
package accelbyte

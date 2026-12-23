// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package docs embeds the user and developer documentation (Markdown) and
// defines its navigation. <domain>/docs (and dashboard.<domain>/docs) serve the public guides, admin.<domain>/docs the admin guide; the same files
// are readable on the code forge.
package docs

import "embed"

// FS holds README.md (the index) and the guides.
//
//go:embed README.md user/*.md developer/*.md admin/*.md legal/*.md
var FS embed.FS

// Page is one document; Slug is its path without ".md", e.g. "user/stacks".
type Page struct {
	Slug  string
	Title string
}

// Section is a guide shown as a group in the sidebar.
type Section struct {
	Title string
	Pages []Page
}

// Nav is the reading order: the sidebar and the previous/next links follow it.
var Nav = []Section{
	{Title: "User guide", Pages: []Page{
		{"user/getting-started", "Getting started"},
		{"user/deploy-an-app", "Deploy your own app"},
		{"user/choose-a-region", "Choose a region"},
		{"user/move-an-app", "Move an app to another region"},
		{"user/stacks", "Choose your stack"},
		{"user/environment-variables", "Environment variables"},
		{"user/custom-domains", "Use your own domain"},
		{"user/logs-and-troubleshooting", "Logs and troubleshooting"},
		{"user/platform-status", "Check the platform's status"},
		{"user/health-checks", "Health checks"},
		{"user/storage", "Keep your app's files"},
		{"user/databases", "Databases"},
		{"user/plans-and-limits", "Plans and limits"},
		{"user/choose-app-size", "Choose your app's size"},
		{"user/get-the-student-plan", "Get the student plan"},
		{"user/account-and-security", "Account and security"},
		{"user/sign-in-with-a-forge", "Log in with GitHub, GitLab or Codeberg"},
	}},
	{Title: "Developer guide", Pages: []Page{
		{"developer/overview", "Developer overview"},
		{"developer/authentication", "Authentication"},
		{"developer/api-reference", "API reference"},
		{"developer/build-and-runtime", "Builds and runtime"},
		{"developer/ci-cd", "Deploy from CI"},
		{"developer/mcp", "AI assistants (MCP)"},
	}},
}

// PlaceholderDomain is the example domain used in the documents; the
// dashboard replaces it with the platform's real domain.
const PlaceholderDomain = "fodycloud.example"

// PlansMarker precedes the default plans table; the dashboard replaces the
// table that follows it with the platform's live plans.
const PlansMarker = "<!-- fodycloud:plans -->"

// AdminNav is the admin guide, served only on admin.<domain>/docs to signed-in
// admins. Its first page is the guide's home.
var AdminNav = []Section{
	{Title: "Admin guide", Pages: []Page{
		{"admin/overview", "Admin overview"},
		{"admin/plans", "Plans"},
		{"admin/plan-grants", "Plan grants"},
		{"admin/users-and-suspensions", "Users and suspensions"},
		{"admin/abuse-and-bans", "Abuse and repository bans"},
		{"admin/regions-and-servers", "Regions and servers"},
		{"admin/status-and-incidents", "Status and incidents"},
		{"admin/api", "Admin API"},
	}},
}

// LegalNav lists the policies served at <domain>/legal/… and accepted at
// sign-up. Their placeholders (%OPERATOR_NAME%…) come from the operator's
// settings.
var LegalNav = []Section{
	{Title: "Legal", Pages: []Page{
		{"legal/terms", "Terms of service"},
		{"legal/acceptable-use", "Acceptable-use policy"},
		{"legal/privacy", "Privacy policy"},
		{"legal/changes", "What changed"},
	}},
	{Title: "Earlier versions", Pages: []Page{
		{"legal/terms-2026-12-05", "Terms of service (5 December 2026)"},
		{"legal/acceptable-use-2026-12-05", "Acceptable-use policy (5 December 2026)"},
		{"legal/privacy-2026-12-05", "Privacy policy (5 December 2026)"},
		{"legal/terms-2026-11-26", "Terms of service (26 November 2026)"},
		{"legal/acceptable-use-2026-11-26", "Acceptable-use policy (26 November 2026)"},
		{"legal/privacy-2026-11-26", "Privacy policy (26 November 2026)"},
	}},
}

// LegalVersion identifies the current policies; it is stored with each
// student's acceptance. When the texts change materially, change it, list
// the changes in legal/changes.md and keep the earlier texts as
// legal/<page>-<old version>.md (in LegalNav): the control plane then
// announces the new version to the students who accepted an earlier one,
// effective 30 days after its first start with it (service/legal.go).
//
// LegalEffectiveDate is shown until that announcement is recorded (the
// first minute of a new platform): the pages then show the date it
// recorded.
const (
	LegalVersion       = "2026-12-23"
	LegalEffectiveDate = "23 December 2026"
)

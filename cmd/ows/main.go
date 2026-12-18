package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/astelmach20/outlook-workspace-cli/internal/auth"
	"github.com/astelmach20/outlook-workspace-cli/internal/graph"
	"github.com/astelmach20/outlook-workspace-cli/internal/output"
)

var version = "dev"

const messageFields = "id,internetMessageId,conversationId,subject,from,toRecipients,ccRecipients,receivedDateTime,isRead,hasAttachments,bodyPreview,webLink"

type app struct {
	out    io.Writer
	errOut io.Writer
	in     io.Reader
	graph  *graph.Client
	auth   *auth.Manager
	format string
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	format, args, err := globalFlags(args)
	if err != nil {
		fmt.Fprintln(errOut, "ows: error:", err)
		return 2
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		usage(out)
		return 0
	}
	if args[0] == "version" || args[0] == "--version" {
		fmt.Fprintln(out, "ows "+version)
		return 0
	}
	manager, err := auth.New()
	if err != nil && !(args[0] == "auth" && len(args) > 1 && args[1] == "setup") {
		fmt.Fprintln(errOut, "ows: error:", err)
		return 1
	}
	a := &app{out: out, errOut: errOut, in: in, auth: manager, format: format}
	if manager != nil {
		a.graph = graph.New(manager)
	}
	var result any
	switch args[0] {
	case "auth":
		result, err = a.authCommand(args[1:])
	case "mail":
		result, err = a.mailCommand(args[1:])
	case "folders":
		result, err = a.foldersCommand(args[1:])
	case "drive":
		result, err = a.driveCommand(args[1:])
	case "api":
		result, err = a.apiCommand(args[1:])
	default:
		err = fmt.Errorf("unknown command %q", args[0])
	}
	if err != nil {
		fmt.Fprintln(errOut, "ows: error:", err)
		return 1
	}
	if result != nil {
		if err := output.Write(out, result, format); err != nil {
			fmt.Fprintln(errOut, "ows: error:", err)
			return 1
		}
	}
	return 0
}

func globalFlags(args []string) (string, []string, error) {
	format := "json"
	result := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--format" {
			if i+1 >= len(args) {
				return "", nil, errors.New("--format requires json or table")
			}
			format = args[i+1]
			i++
		} else {
			result = append(result, args[i])
		}
	}
	if format != "json" && format != "table" {
		return "", nil, fmt.Errorf("invalid format %q", format)
	}
	return format, result, nil
}

func (a *app) authCommand(args []string) (any, error) {
	if len(args) == 0 {
		return nil, errors.New("usage: ows auth <setup|login|status|logout>")
	}
	switch args[0] {
	case "setup":
		return map[string]any{
			"steps": []string{
				"Create an app registration in Microsoft Entra",
				"Enable Allow public client flows under Authentication",
				"Add delegated User.Read, Mail.ReadWrite, Mail.Send, and Files.ReadWrite Microsoft Graph permissions",
				"Export OWS_CLIENT_ID=<application-client-id>, then run `ows auth login`",
			},
			"docs": "https://github.com/astelmach20/outlook-workspace-cli#authentication",
		}, nil
	case "login":
		tokens, err := a.auth.Login(context.Background(), a.errOut)
		if err != nil {
			return nil, err
		}
		profile, err := a.graph.Do(context.Background(), http.MethodGet, "/me", url.Values{"$select": {"displayName,mail,userPrincipalName"}}, nil)
		return map[string]any{"authenticated": err == nil, "account": profile, "scope": tokens.Scope}, err
	case "status":
		return auth.Status(a.auth), nil
	case "logout":
		ok, err := a.auth.Logout()
		return map[string]any{"logged_out": ok}, err
	default:
		return nil, fmt.Errorf("unknown auth action %q", args[0])
	}
}

func (a *app) mailCommand(args []string) (any, error) {
	if len(args) == 0 {
		return nil, errors.New("usage: ows mail <+triage|list|+search|+get|+send|+reply|+reply-all|+forward|+mark-read|+mark-unread|+move|+archive|+delete|+attachments|+download>")
	}
	ctx := context.Background()
	action := args[0]
	switch action {
	case "+triage":
		fs := newFlags(action)
		limit := fs.Int("limit", 25, "maximum messages")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, err
		}
		params := url.Values{"$filter": {"isRead eq false"}, "$orderby": {"receivedDateTime desc"}, "$top": {strconv.Itoa(*limit)}, "$select": {messageFields}}
		return a.graph.Do(ctx, http.MethodGet, "/me/mailFolders/inbox/messages", params, nil)
	case "list", "+search":
		fs := newFlags(action)
		query := fs.String("query", "", "Graph message search text/KQL")
		filter := fs.String("filter", "", "OData filter")
		folder := fs.String("folder", "", "well-known folder name or ID")
		limit := fs.Int("limit", 25, "maximum messages per page")
		all := fs.Bool("page-all", false, "fetch all pages")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, err
		}
		path := "/me/messages"
		if *folder != "" {
			path = "/me/mailFolders/" + url.PathEscape(*folder) + "/messages"
		}
		params := url.Values{"$top": {strconv.Itoa(*limit)}, "$select": {messageFields}}
		if *query != "" {
			params.Set("$search", `"`+*query+`"`)
		} else {
			params.Set("$orderby", "receivedDateTime desc")
		}
		if *filter != "" {
			params.Set("$filter", *filter)
		}
		if *all {
			return a.graph.All(ctx, path, params)
		}
		return a.graph.Do(ctx, http.MethodGet, path, params, nil)
	case "+get":
		id, err := requiredValue(args[1:], "message-id")
		if err != nil {
			return nil, err
		}
		return a.graph.Do(ctx, http.MethodGet, "/me/messages/"+url.PathEscape(id), nil, nil)
	case "+send":
		fs := newFlags(action)
		to := fs.String("to", "", "comma-separated recipients")
		cc := fs.String("cc", "", "comma-separated CC recipients")
		bcc := fs.String("bcc", "", "comma-separated BCC recipients")
		subject := fs.String("subject", "", "subject")
		body := fs.String("body", "", "message body; stdin if omitted")
		bodyFile := fs.String("body-file", "", "read body from file")
		html := fs.Bool("html", false, "send HTML body")
		noSave := fs.Bool("no-save", false, "do not save to Sent Items")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, err
		}
		if *to == "" || *subject == "" {
			return nil, errors.New("--to and --subject are required")
		}
		content, err := readBody(a.in, *body, *bodyFile)
		if err != nil {
			return nil, err
		}
		payload := map[string]any{"message": map[string]any{"subject": *subject, "body": bodyValue(content, *html), "toRecipients": recipients(*to), "ccRecipients": recipients(*cc), "bccRecipients": recipients(*bcc)}, "saveToSentItems": !*noSave}
		_, err = a.graph.Do(ctx, http.MethodPost, "/me/sendMail", nil, payload)
		return map[string]any{"sent": err == nil}, err
	case "+reply", "+reply-all":
		fs := newFlags(action)
		id := fs.String("message-id", "", "message ID")
		body := fs.String("body", "", "reply body; stdin if omitted")
		bodyFile := fs.String("body-file", "", "read body from file")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, err
		}
		if *id == "" {
			return nil, errors.New("--message-id is required")
		}
		content, err := readBody(a.in, *body, *bodyFile)
		if err != nil {
			return nil, err
		}
		endpoint := "reply"
		if action == "+reply-all" {
			endpoint = "replyAll"
		}
		_, err = a.graph.Do(ctx, http.MethodPost, "/me/messages/"+url.PathEscape(*id)+"/"+endpoint, nil, map[string]any{"comment": content})
		return map[string]any{"sent": err == nil, "action": endpoint, "message_id": *id}, err
	case "+forward":
		fs := newFlags(action)
		id := fs.String("message-id", "", "message ID")
		to := fs.String("to", "", "comma-separated recipients")
		body := fs.String("body", "", "comment; stdin if omitted")
		bodyFile := fs.String("body-file", "", "read body from file")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, err
		}
		if *id == "" || *to == "" {
			return nil, errors.New("--message-id and --to are required")
		}
		content, err := readBody(a.in, *body, *bodyFile)
		if err != nil {
			return nil, err
		}
		_, err = a.graph.Do(ctx, http.MethodPost, "/me/messages/"+url.PathEscape(*id)+"/forward", nil, map[string]any{"comment": content, "toRecipients": recipients(*to)})
		return map[string]any{"sent": err == nil, "action": "forward", "message_id": *id}, err
	case "+mark-read", "+mark-unread":
		id, err := requiredValue(args[1:], "message-id")
		if err != nil {
			return nil, err
		}
		return a.graph.Do(ctx, http.MethodPatch, "/me/messages/"+url.PathEscape(id), nil, map[string]any{"isRead": action == "+mark-read"})
	case "+move":
		fs := newFlags(action)
		id := fs.String("message-id", "", "message ID")
		destination := fs.String("destination", "", "destination folder name or ID")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, err
		}
		if *id == "" || *destination == "" {
			return nil, errors.New("--message-id and --destination are required")
		}
		return a.graph.Do(ctx, http.MethodPost, "/me/messages/"+url.PathEscape(*id)+"/move", nil, map[string]any{"destinationId": *destination})
	case "+archive":
		id, err := requiredValue(args[1:], "message-id")
		if err != nil {
			return nil, err
		}
		return a.graph.Do(ctx, http.MethodPost, "/me/messages/"+url.PathEscape(id)+"/move", nil, map[string]any{"destinationId": "archive"})
	case "+delete":
		id, err := requiredValue(args[1:], "message-id")
		if err != nil {
			return nil, err
		}
		_, err = a.graph.Do(ctx, http.MethodDelete, "/me/messages/"+url.PathEscape(id), nil, nil)
		return map[string]any{"deleted": err == nil, "message_id": id}, err
	case "+attachments":
		id, err := requiredValue(args[1:], "message-id")
		if err != nil {
			return nil, err
		}
		return a.graph.Do(ctx, http.MethodGet, "/me/messages/"+url.PathEscape(id)+"/attachments", nil, nil)
	case "+download":
		fs := newFlags(action)
		id := fs.String("message-id", "", "message ID")
		attachmentID := fs.String("attachment-id", "", "attachment ID")
		file := fs.String("output", "", "output path")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, err
		}
		if *id == "" || *attachmentID == "" {
			return nil, errors.New("--message-id and --attachment-id are required")
		}
		result, err := a.graph.Do(ctx, http.MethodGet, "/me/messages/"+url.PathEscape(*id)+"/attachments/"+url.PathEscape(*attachmentID), nil, nil)
		if err != nil {
			return nil, err
		}
		attachment, ok := result.(map[string]any)
		if !ok {
			return nil, errors.New("unexpected attachment response")
		}
		encoded, _ := attachment["contentBytes"].(string)
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || encoded == "" {
			return nil, errors.New("attachment has no downloadable contentBytes")
		}
		if *file != "" {
			// The caller chose this path, so it is written as given.
			if err := os.WriteFile(*file, data, 0o600); err != nil {
				return nil, err
			}
		} else {
			// The attachment's name comes from the sender: keep only a plain
			// file name in the current directory, and never replace a file.
			name, _ := attachment["name"].(string)
			safe := attachmentFileName(name)
			if safe == "" {
				safe = attachmentFileName(*attachmentID)
			}
			if safe == "" {
				safe = "attachment"
			}
			saved, err := createNewFile(safe, data)
			if err != nil {
				return nil, err
			}
			*file = saved
		}
		absolute, _ := filepath.Abs(*file)
		return map[string]any{"saved": absolute, "bytes": len(data)}, nil
	default:
		return nil, fmt.Errorf("unknown mail action %q", action)
	}
}

func (a *app) foldersCommand(args []string) (any, error) {
	if len(args) == 0 {
		return nil, errors.New("usage: ows folders <list|create>")
	}
	ctx := context.Background()
	switch args[0] {
	case "list":
		fs := newFlags("folders list")
		limit := fs.Int("limit", 100, "maximum folders")
		all := fs.Bool("page-all", false, "fetch all pages")
		hidden := fs.Bool("hidden", false, "include hidden folders")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, err
		}
		params := url.Values{"$top": {strconv.Itoa(*limit)}, "includeHiddenFolders": {strconv.FormatBool(*hidden)}}
		if *all {
			return a.graph.All(ctx, "/me/mailFolders", params)
		}
		return a.graph.Do(ctx, http.MethodGet, "/me/mailFolders", params, nil)
	case "create":
		name, err := requiredValue(args[1:], "name")
		if err != nil {
			return nil, err
		}
		return a.graph.Do(ctx, http.MethodPost, "/me/mailFolders", nil, map[string]any{"displayName": name})
	default:
		return nil, fmt.Errorf("unknown folders action %q", args[0])
	}
}

func (a *app) apiCommand(args []string) (any, error) {
	if len(args) < 2 {
		return nil, errors.New("usage: ows api METHOD PATH [--params JSON] [--json JSON]")
	}
	fs := newFlags("api")
	paramsJSON := fs.String("params", "", "JSON query parameters")
	bodyJSON := fs.String("json", "", "JSON body")
	if err := fs.Parse(args[2:]); err != nil {
		return nil, err
	}
	params := url.Values{}
	if *paramsJSON != "" {
		var raw map[string]any
		if err := json.Unmarshal([]byte(*paramsJSON), &raw); err != nil {
			return nil, err
		}
		for key, value := range raw {
			params.Set(key, fmt.Sprint(value))
		}
	}
	var body any
	if *bodyJSON != "" {
		if err := json.Unmarshal([]byte(*bodyJSON), &body); err != nil {
			return nil, err
		}
	}
	return a.graph.Do(context.Background(), strings.ToUpper(args[0]), args[1], params, body)
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func requiredValue(args []string, name string) (string, error) {
	fs := newFlags(name)
	value := fs.String(name, "", name)
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if *value == "" {
		return "", fmt.Errorf("--%s is required", name)
	}
	return *value, nil
}

func recipients(csv string) []map[string]any {
	result := make([]map[string]any, 0)
	for _, address := range strings.Split(csv, ",") {
		if address = strings.TrimSpace(address); address != "" {
			result = append(result, map[string]any{"emailAddress": map[string]string{"address": address}})
		}
	}
	return result
}

func bodyValue(content string, html bool) map[string]string {
	typeName := "Text"
	if html {
		typeName = "HTML"
	}
	return map[string]string{"contentType": typeName, "content": content}
}

func readBody(in io.Reader, inline, filename string) (string, error) {
	if filename != "" {
		data, err := os.ReadFile(filename)
		return string(data), err
	}
	if inline != "" {
		return inline, nil
	}
	data, err := io.ReadAll(in)
	return string(data), err
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `Outlook Workspace CLI (ows)

Usage:
  ows [--format json|table] <command>

Commands:
  auth setup|login|status|logout
  mail +triage|list|+search|+get|+send|+reply|+reply-all|+forward
  mail +mark-read|+mark-unread|+move|+archive|+delete|+attachments|+download
  folders list|create
  drive quota|list|+search|+largest|+get|+download|+upload|mkdir|+move|+rename|+delete
  api METHOD PATH
  version

Run "ows <command>" without an action to see its usage.`)
}

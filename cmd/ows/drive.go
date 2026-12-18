package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/astelmach20/outlook-workspace-cli/internal/graph"
)

const driveItemFields = "id,name,size,file,folder,createdDateTime,lastModifiedDateTime,parentReference,webUrl"

func (a *app) driveCommand(args []string) (any, error) {
	if len(args) == 0 {
		return nil, errors.New("usage: ows drive <quota|list|+search|+largest|+get|+download|+upload|mkdir|+move|+rename|+delete>")
	}
	ctx := context.Background()
	action := args[0]
	switch action {
	case "quota", "+quota":
		if len(args) > 1 {
			return nil, fmt.Errorf("unexpected arguments: %s", strings.Join(args[1:], " "))
		}
		params := url.Values{"$select": {"id,name,driveType,owner,quota"}}
		return a.graph.Do(ctx, http.MethodGet, "/me/drive", params, nil)

	case "list":
		fs := newFlags("drive list")
		remotePath := fs.String("path", "", "OneDrive folder path (defaults to root)")
		itemID := fs.String("item-id", "", "OneDrive folder item ID")
		limit := fs.Int("limit", 100, "maximum items per page")
		all := fs.Bool("page-all", false, "fetch all pages")
		orderBy := fs.String("order-by", "", "OData orderby expression (e.g. 'size desc', 'name asc')")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		endpoint, err := driveChildrenEndpoint(*itemID, *remotePath)
		if err != nil {
			return nil, err
		}
		params := url.Values{"$top": {strconv.Itoa(*limit)}, "$select": {driveItemFields}}
		if *orderBy != "" {
			params.Set("$orderby", *orderBy)
		}
		if *all {
			res, err := a.graph.All(ctx, endpoint, params)
			return stripDownloadURLs(res), err
		}
		res, err := a.graph.Do(ctx, http.MethodGet, endpoint, params, nil)
		return stripDownloadURLs(res), err

	case "+search":
		fs := newFlags("drive +search")
		query := fs.String("query", "", "search query text")
		limit := fs.Int("limit", 25, "maximum results per page")
		all := fs.Bool("page-all", false, "fetch all pages")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*query) == "" {
			return nil, errors.New("--query is required")
		}
		escapedQuery := url.PathEscape(strings.ReplaceAll(*query, "'", "''"))
		endpoint := fmt.Sprintf("/me/drive/root/search(q='%s')", escapedQuery)
		params := url.Values{"$top": {strconv.Itoa(*limit)}, "$select": {driveItemFields}}
		if *all {
			res, err := a.graph.All(ctx, endpoint, params)
			return stripDownloadURLs(res), err
		}
		res, err := a.graph.Do(ctx, http.MethodGet, endpoint, params, nil)
		return stripDownloadURLs(res), err

	case "+largest":
		fs := newFlags("drive +largest")
		remotePath := fs.String("path", "", "limit scan to folder path (defaults to entire drive)")
		itemID := fs.String("item-id", "", "limit scan to folder item ID")
		limit := fs.Int("limit", 25, "maximum files to return")
		minMB := fs.Float64("min-mb", 0, "minimum file size in MB")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		if *itemID != "" && *remotePath != "" {
			return nil, errors.New("specify only one of --item-id or --path")
		}
		return a.driveLargest(ctx, *itemID, *remotePath, *limit, int64(*minMB*1024*1024))

	case "+get":
		fs := newFlags("drive +get")
		remotePath := fs.String("path", "", "OneDrive item path")
		itemID := fs.String("item-id", "", "OneDrive item ID")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		endpoint, err := driveItemEndpoint(*itemID, *remotePath, "", true)
		if err != nil {
			return nil, err
		}
		res, err := a.graph.Do(ctx, http.MethodGet, endpoint, url.Values{"$select": {driveItemFields}}, nil)
		return stripDownloadURLs(res), err

	case "+download":
		fs := newFlags("drive +download")
		remotePath := fs.String("path", "", "OneDrive file path")
		itemID := fs.String("item-id", "", "OneDrive file item ID")
		outputFile := fs.String("output", "", "local output file path")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		contentEndpoint, err := driveItemEndpoint(*itemID, *remotePath, "/content", true)
		if err != nil {
			return nil, err
		}
		targetFile := *outputFile
		explicitOutput := targetFile != ""
		if !explicitOutput {
			if *remotePath != "" {
				targetFile = path.Base(strings.TrimRight(*remotePath, "/"))
			} else {
				metaEndpoint, err := driveItemEndpoint(*itemID, "", "", true)
				if err != nil {
					return nil, err
				}
				metaRaw, err := a.graph.Do(ctx, http.MethodGet, metaEndpoint, url.Values{"$select": {"id,name"}}, nil)
				if err != nil {
					return nil, err
				}
				if meta, ok := metaRaw.(map[string]any); ok {
					targetFile, _ = meta["name"].(string)
				}
			}
			targetFile = filepath.Base(targetFile)
			if targetFile == "" || targetFile == "." || targetFile == ".." || targetFile == "/" {
				targetFile = *itemID
			}
		}
		if targetFile == "" {
			return nil, errors.New("could not determine output filename; pass --output")
		}
		if info, err := os.Stat(targetFile); err == nil {
			if info.IsDir() {
				return nil, fmt.Errorf("output path %q is a directory", targetFile)
			}
			if !explicitOutput {
				return nil, fmt.Errorf("destination %q already exists; pass --output %q to overwrite", targetFile, targetFile)
			}
		}
		tmpFile, err := os.CreateTemp(filepath.Dir(targetFile), ".ows-download-*")
		if err != nil {
			return nil, err
		}
		tmpPath := tmpFile.Name()
		if err := tmpFile.Chmod(0o600); err != nil {
			tmpFile.Close()
			_ = os.Remove(tmpPath)
			return nil, err
		}
		n, dlErr := a.graph.Download(ctx, contentEndpoint, nil, tmpFile)
		closeErr := tmpFile.Close()
		if dlErr != nil {
			_ = os.Remove(tmpPath)
			return nil, dlErr
		}
		if closeErr != nil {
			_ = os.Remove(tmpPath)
			return nil, closeErr
		}
		if explicitOutput {
			if err := os.Rename(tmpPath, targetFile); err != nil {
				_ = os.Remove(tmpPath)
				return nil, err
			}
		} else {
			if err := os.Link(tmpPath, targetFile); err != nil {
				_ = os.Remove(tmpPath)
				if errors.Is(err, os.ErrExist) {
					return nil, fmt.Errorf("destination %q already exists; pass --output %q to overwrite", targetFile, targetFile)
				}
				return nil, err
			}
			_ = os.Remove(tmpPath)
		}
		absolute, _ := filepath.Abs(targetFile)
		return map[string]any{"saved": absolute, "bytes": n}, nil

	case "+upload":
		fs := newFlags("drive +upload")
		localFile := fs.String("file", "", "local file path to upload")
		remotePath := fs.String("path", "", "remote OneDrive destination path (e.g. Documents/report.pdf)")
		parentID := fs.String("parent-id", "", "remote parent folder item ID")
		name := fs.String("name", "", "remote filename (used with --parent-id; defaults to local filename)")
		conflict := fs.String("conflict", "replace", "conflict behavior: replace, rename, or fail")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		if *localFile == "" {
			return nil, errors.New("--file is required")
		}
		if *remotePath != "" && *parentID != "" {
			return nil, errors.New("specify only one of --path or --parent-id")
		}
		if *remotePath != "" && *name != "" {
			return nil, errors.New("specify only one of --path or --name")
		}
		if *name != "" {
			if err := validateItemName(*name); err != nil {
				return nil, err
			}
		}
		if err := validateConflictBehavior(*conflict); err != nil {
			return nil, err
		}
		f, err := os.Open(*localFile)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			return nil, fmt.Errorf("%s is a directory", *localFile)
		}
		var targetBase string
		if *parentID != "" {
			fileName := *name
			if fileName == "" {
				fileName = filepath.Base(*localFile)
			}
			targetBase = "/me/drive/items/" + url.PathEscape(*parentID) + ":/" + url.PathEscape(fileName) + ":"
		} else {
			destPath := *remotePath
			if destPath == "" {
				if *name != "" {
					destPath = *name
				} else {
					destPath = filepath.Base(*localFile)
				}
			}
			encoded, err := encodeDrivePath(destPath)
			if err != nil {
				return nil, err
			}
			if encoded == "" {
				return nil, errors.New("invalid remote --path")
			}
			targetBase = "/me/drive/root:/" + encoded + ":"
		}
		if info.Size() <= graph.SimpleUploadMaxBytes {
			data, err := io.ReadAll(io.LimitReader(f, graph.SimpleUploadMaxBytes+1))
			if err != nil {
				return nil, err
			}
			if int64(len(data)) <= graph.SimpleUploadMaxBytes {
				params := url.Values{"@microsoft.graph.conflictBehavior": {*conflict}}
				res, err := a.graph.PutContent(ctx, targetBase+"/content", params, data, "")
				return stripDownloadURLs(res), err
			}
			info, err = f.Stat()
			if err != nil {
				return nil, err
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
		}
		res, err := a.graph.UploadSession(ctx, targetBase+"/createUploadSession", f, info.Size(), *conflict)
		return stripDownloadURLs(res), err

	case "mkdir":
		fs := newFlags("drive mkdir")
		name := fs.String("name", "", "new folder name")
		remotePath := fs.String("path", "", "parent folder path (defaults to root)")
		parentID := fs.String("parent-id", "", "parent folder item ID")
		conflict := fs.String("conflict", "fail", "conflict behavior: fail, rename, or replace")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" {
			return nil, errors.New("--name is required")
		}
		if err := validateConflictBehavior(*conflict); err != nil {
			return nil, err
		}
		endpoint, err := driveChildrenEndpoint(*parentID, *remotePath)
		if err != nil {
			return nil, err
		}
		payload := map[string]any{
			"name":                              *name,
			"folder":                            map[string]any{},
			"@microsoft.graph.conflictBehavior": *conflict,
		}
		res, err := a.graph.Do(ctx, http.MethodPost, endpoint, nil, payload)
		return stripDownloadURLs(res), err

	case "+move":
		fs := newFlags("drive +move")
		remotePath := fs.String("path", "", "source item path")
		itemID := fs.String("item-id", "", "source item ID")
		destID := fs.String("destination-id", "", "destination folder item ID")
		destPath := fs.String("destination-path", "", "destination folder path (use '/' for root)")
		newName := fs.String("name", "", "optional new name after move")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		endpoint, err := driveItemEndpoint(*itemID, *remotePath, "", true)
		if err != nil {
			return nil, err
		}
		if (*destID == "" && *destPath == "") || (*destID != "" && *destPath != "") {
			return nil, errors.New("specify exactly one of --destination-id or --destination-path")
		}
		targetParentID := *destID
		if targetParentID == "" {
			resolved, err := a.resolveDriveItemID(ctx, *destPath)
			if err != nil {
				return nil, fmt.Errorf("resolve destination %q: %w", *destPath, err)
			}
			targetParentID = resolved
		}
		payload := map[string]any{
			"parentReference": map[string]any{"id": targetParentID},
		}
		if *newName != "" {
			payload["name"] = *newName
		}
		res, err := a.graph.Do(ctx, http.MethodPatch, endpoint, nil, payload)
		return stripDownloadURLs(res), err

	case "+rename":
		fs := newFlags("drive +rename")
		remotePath := fs.String("path", "", "item path")
		itemID := fs.String("item-id", "", "item ID")
		newName := fs.String("name", "", "new item name")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*newName) == "" {
			return nil, errors.New("--name is required")
		}
		endpoint, err := driveItemEndpoint(*itemID, *remotePath, "", true)
		if err != nil {
			return nil, err
		}
		res, err := a.graph.Do(ctx, http.MethodPatch, endpoint, nil, map[string]any{"name": *newName})
		return stripDownloadURLs(res), err

	case "+delete":
		fs := newFlags("drive +delete")
		remotePath := fs.String("path", "", "item path")
		itemID := fs.String("item-id", "", "item ID")
		permanent := fs.Bool("permanent", false, "permanently delete (bypass Recycle Bin)")
		if err := parseDriveFlags(fs, args[1:]); err != nil {
			return nil, err
		}
		endpoint, err := driveItemEndpoint(*itemID, *remotePath, "", true)
		if err != nil {
			return nil, err
		}
		if *permanent {
			id := *itemID
			if id == "" {
				id, err = a.resolveDriveItemID(ctx, *remotePath)
				if err != nil {
					return nil, err
				}
			}
			_, err = a.graph.Do(ctx, http.MethodPost, "/me/drive/items/"+url.PathEscape(id)+"/permanentDelete", nil, nil)
			return map[string]any{"deleted": err == nil, "permanent": true, "item_id": id}, err
		}
		_, err = a.graph.Do(ctx, http.MethodDelete, endpoint, nil, nil)
		resp := map[string]any{"deleted": err == nil, "permanent": false}
		if *itemID != "" {
			resp["item_id"] = *itemID
		} else {
			resp["path"] = *remotePath
		}
		return resp, err

	default:
		return nil, fmt.Errorf("unknown drive action %q", action)
	}
}

func (a *app) driveLargest(ctx context.Context, itemID, remotePath string, limit int, minBytes int64) (any, error) {
	if limit <= 0 {
		limit = 25
	}
	type rankedFile struct {
		size int64
		item map[string]any
	}
	var files []rankedFile
	var scannedFiles int
	var scannedBytes int64

	recordItem := func(row map[string]any, resolvedPath string) {
		if _, deleted := row["deleted"]; deleted {
			return
		}
		if _, isFolder := row["folder"]; isFolder {
			return
		}
		size := jsonInt64(row["size"])
		scannedFiles++
		scannedBytes += size
		if size < minBytes {
			return
		}
		entry := map[string]any{
			"id":                   row["id"],
			"name":                 row["name"],
			"path":                 resolvedPath,
			"size":                 size,
			"lastModifiedDateTime": row["lastModifiedDateTime"],
			"file":                 row["file"],
		}
		if webURL, ok := row["webUrl"]; ok {
			entry["webUrl"] = webURL
		}
		files = append(files, rankedFile{size: size, item: entry})
	}

	if itemID == "" && strings.Trim(remotePath, "/") == "" {
		params := url.Values{
			"$select": {"id,name,size,file,folder,root,lastModifiedDateTime,parentReference,deleted,webUrl"},
			"$top":    {"200"},
		}
		all, err := a.graph.All(ctx, "/me/drive/root/delta", params)
		if err != nil {
			return nil, err
		}
		rows, _ := all["value"].([]any)
		// Consolidate delta entries by item ID (last occurrence wins per Graph delta semantics).
		latestByID := make(map[string]map[string]any, len(rows))
		order := make([]string, 0, len(rows))
		var unkeyed []map[string]any
		for _, raw := range rows {
			row, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			id, _ := row["id"].(string)
			if id == "" {
				unkeyed = append(unkeyed, row)
				continue
			}
			if _, exists := latestByID[id]; !exists {
				order = append(order, id)
			}
			latestByID[id] = row
		}
		for _, id := range order {
			row := latestByID[id]
			recordItem(row, resolveDeltaItemPath(row, latestByID))
		}
		for _, row := range unkeyed {
			recordItem(row, driveDisplayPath(row))
		}
	} else {
		startEndpoint, err := driveChildrenEndpoint(itemID, remotePath)
		if err != nil {
			return nil, err
		}
		queue := []string{startEndpoint}
		params := url.Values{
			"$select": {driveItemFields},
			"$top":    {"200"},
		}
		for len(queue) > 0 {
			current := queue[0]
			queue = queue[1:]
			all, err := a.graph.All(ctx, current, params)
			if err != nil {
				return nil, err
			}
			rows, _ := all["value"].([]any)
			for _, raw := range rows {
				row, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if _, isFolder := row["folder"]; isFolder {
					if id, _ := row["id"].(string); id != "" {
						queue = append(queue, "/me/drive/items/"+url.PathEscape(id)+"/children")
					}
					continue
				}
				recordItem(row, driveDisplayPath(row))
			}
		}
	}

	sort.Slice(files, func(i, j int) bool {
		if files[i].size != files[j].size {
			return files[i].size > files[j].size
		}
		return fmt.Sprint(files[i].item["path"]) < fmt.Sprint(files[j].item["path"])
	})
	if len(files) > limit {
		files = files[:limit]
	}
	values := make([]any, 0, len(files))
	for _, f := range files {
		values = append(values, f.item)
	}
	return map[string]any{
		"value":         values,
		"count":         len(values),
		"scanned_files": scannedFiles,
		"scanned_bytes": scannedBytes,
	}, nil
}

func (a *app) resolveDriveItemID(ctx context.Context, remotePath string) (string, error) {
	endpoint, err := driveItemEndpoint("", remotePath, "", false)
	if err != nil {
		return "", err
	}
	raw, err := a.graph.Do(ctx, http.MethodGet, endpoint, url.Values{"$select": {"id"}}, nil)
	if err != nil {
		return "", err
	}
	item, ok := raw.(map[string]any)
	if !ok {
		return "", fmt.Errorf("unexpected item response: %T", raw)
	}
	id, _ := item["id"].(string)
	if id == "" {
		return "", errors.New("resolved item missing id")
	}
	return id, nil
}

func driveChildrenEndpoint(itemID, remotePath string) (string, error) {
	if itemID != "" && remotePath != "" {
		return "", errors.New("specify only one of --item-id or --path")
	}
	if itemID != "" {
		return "/me/drive/items/" + url.PathEscape(itemID) + "/children", nil
	}
	encoded, err := encodeDrivePath(remotePath)
	if err != nil {
		return "", err
	}
	if encoded == "" {
		return "/me/drive/root/children", nil
	}
	return "/me/drive/root:/" + encoded + ":/children", nil
}

func driveItemEndpoint(itemID, remotePath, suffix string, requireTarget bool) (string, error) {
	if itemID != "" && remotePath != "" {
		return "", errors.New("specify only one of --item-id or --path")
	}
	if itemID != "" {
		return "/me/drive/items/" + url.PathEscape(itemID) + suffix, nil
	}
	encoded, err := encodeDrivePath(remotePath)
	if err != nil {
		return "", err
	}
	if encoded == "" {
		if requireTarget {
			return "", errors.New("specify --item-id or --path")
		}
		return "/me/drive/root" + suffix, nil
	}
	if suffix == "" {
		return "/me/drive/root:/" + encoded, nil
	}
	return "/me/drive/root:/" + encoded + ":" + suffix, nil
}

func encodeDrivePath(remotePath string) (string, error) {
	cleaned := strings.Trim(remotePath, "/")
	if cleaned == "" {
		return "", nil
	}
	parts := strings.Split(cleaned, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return "", fmt.Errorf("invalid drive path %q: parent-directory segment '..' is not allowed", remotePath)
		}
		if strings.TrimSpace(part) != part {
			return "", fmt.Errorf("invalid drive path %q: segment %q has leading or trailing whitespace", remotePath, part)
		}
		out = append(out, url.PathEscape(part))
	}
	return strings.Join(out, "/"), nil
}

func validateItemName(name string) error {
	if name == "" || strings.TrimSpace(name) != name || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return fmt.Errorf("invalid item name %q", name)
	}
	return nil
}

func parseDriveFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return nil
}

func validateConflictBehavior(v string) error {
	switch v {
	case "replace", "rename", "fail":
		return nil
	default:
		return fmt.Errorf("invalid --conflict %q (use replace, rename, or fail)", v)
	}
}

func driveDisplayPath(row map[string]any) string {
	name, _ := row["name"].(string)
	if parent, ok := row["parentReference"].(map[string]any); ok {
		parentPath, _ := parent["path"].(string)
		if idx := strings.Index(parentPath, "root:"); idx >= 0 {
			rel := strings.TrimPrefix(parentPath[idx+len("root:"):], "/")
			if decoded, err := url.PathUnescape(rel); err == nil {
				rel = decoded
			}
			if rel != "" {
				return rel + "/" + name
			}
		}
	}
	return name
}

func resolveDeltaItemPath(row map[string]any, byID map[string]map[string]any) string {
	name, _ := row["name"].(string)
	// Walk parentReference.id chain first because Graph delta omits parentReference.path.
	var segments []string
	if name != "" {
		segments = append(segments, name)
	}
	visited := make(map[string]bool)
	if selfID, _ := row["id"].(string); selfID != "" {
		visited[selfID] = true
	}
	cur := row
	for {
		parent, ok := cur["parentReference"].(map[string]any)
		if !ok {
			break
		}
		parentID, _ := parent["id"].(string)
		if parentID == "" || visited[parentID] {
			break
		}
		visited[parentID] = true
		parentRow, exists := byID[parentID]
		if !exists {
			// Fall back to parentReference.path if ancestor wasn't in the delta map.
			if p := driveDisplayPath(cur); p != "" && p != name {
				if len(segments) > 1 {
					// Prepend ancestor path from cur's parentReference.path.
					if idx := strings.Index(fmt.Sprint(parent["path"]), "root:"); idx >= 0 {
						rel := strings.TrimPrefix(fmt.Sprint(parent["path"])[idx+len("root:"):], "/")
						if decoded, err := url.PathUnescape(rel); err == nil {
							rel = decoded
						}
						if rel != "" {
							segments = append(segments, rel)
						}
					}
				} else {
					return p
				}
			}
			break
		}
		if _, isRoot := parentRow["root"]; isRoot {
			break
		}
		if parentName, _ := parentRow["name"].(string); parentName != "" {
			segments = append(segments, parentName)
		}
		cur = parentRow
	}
	if len(segments) <= 1 {
		if fallback := driveDisplayPath(row); fallback != "" {
			return fallback
		}
	}
	for i, j := 0, len(segments)-1; i < j; i, j = i+1, j-1 {
		segments[i], segments[j] = segments[j], segments[i]
	}
	return strings.Join(segments, "/")
}

func stripDownloadURLs(v any) any {
	switch m := v.(type) {
	case map[string]any:
		delete(m, "@microsoft.graph.downloadUrl")
		if vals, ok := m["value"].([]any); ok {
			for _, elem := range vals {
				stripDownloadURLs(elem)
			}
		}
	}
	return v
}

func jsonInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	default:
		return 0
	}
}

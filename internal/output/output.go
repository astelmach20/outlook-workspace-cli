package output

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
)

func Write(w io.Writer, value any, format string) error {
	if format != "table" {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		encoder.SetEscapeHTML(false)
		return encoder.Encode(value)
	}
	root, ok := value.(map[string]any)
	if !ok {
		_, err := fmt.Fprintln(w, value)
		return err
	}
	if quota, ok := root["quota"].(map[string]any); ok {
		used := asFloat(quota["used"])
		total := asFloat(quota["total"])
		remaining := asFloat(quota["remaining"])
		deleted := asFloat(quota["deleted"])
		pct := 0.0
		if total > 0 {
			pct = (used / total) * 100
		}
		_, err := fmt.Fprintf(w, "%s\t%s\t%.1f%%\tremaining=%s\tdeleted=%s\tstate=%s\n",
			humanBytes(used), humanBytes(total), pct, humanBytes(remaining), humanBytes(deleted), text(quota["state"]))
		return err
	}
	if isDriveItem(root) {
		writeDriveItemRow(w, root)
		return nil
	}
	rows, _ := root["value"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if isDriveItem(row) {
			writeDriveItemRow(w, row)
			continue
		}
		from, _ := row["from"].(map[string]any)
		address, _ := from["emailAddress"].(map[string]any)
		sender := text(address["name"])
		if sender == "" {
			sender = text(address["address"])
		}
		unread := ""
		if isRead, ok := row["isRead"].(bool); ok && !isRead {
			unread = "UNREAD"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", text(row["receivedDateTime"]), unread, sender, text(row["subject"]), text(row["id"]))
	}
	return nil
}

func writeDriveItemRow(w io.Writer, row map[string]any) {
	kind := "FILE"
	if _, isFolder := row["folder"]; isFolder {
		kind = "DIR"
	}
	sizeStr := humanBytes(asFloat(row["size"]))
	label := text(row["path"])
	if label == "" {
		label = driveItemDisplayPath(row)
	}
	fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", kind, sizeStr, text(row["lastModifiedDateTime"]), label, text(row["id"]))
}

func isDriveItem(row map[string]any) bool {
	if _, hasSubject := row["subject"]; hasSubject {
		return false
	}
	if _, hasReceived := row["receivedDateTime"]; hasReceived {
		return false
	}
	if _, hasFolder := row["folder"]; hasFolder {
		return true
	}
	if _, hasFile := row["file"]; hasFile {
		return true
	}
	if _, hasPkg := row["package"]; hasPkg {
		return true
	}
	if _, hasRemote := row["remoteItem"]; hasRemote {
		return true
	}
	_, hasParentRef := row["parentReference"]
	_, hasName := row["name"]
	return hasParentRef && hasName
}

func driveItemDisplayPath(row map[string]any) string {
	name := text(row["name"])
	if parent, ok := row["parentReference"].(map[string]any); ok {
		parentPath := text(parent["path"])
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

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	default:
		return 0
	}
}

func humanBytes(b float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v := b
	unit := 0
	for v >= 1024 && unit < len(units)-1 {
		v /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%.0f %s", v, units[unit])
	}
	return fmt.Sprintf("%.1f %s", v, units[unit])
}

func text(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

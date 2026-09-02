package output

import (
	"encoding/json"
	"fmt"
	"io"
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
	rows, _ := root["value"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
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

func text(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

// What the sender has open beside the chat (docs/SIDE-PANEL.md), told to the
// agent on the turn it was sent from.

package httpapi

import (
	"fmt"
	"strings"
)

// sidePanelItem is the one email, chart or file open in the sender's side
// panel. Ref names it: an approval card's id, a card_id, or a path in the
// conversation's workspace. Display metadata from the user's own browser.
type sidePanelItem struct {
	Kind  string `json:"kind"`
	Title string `json:"title,omitempty"`
	Ref   string `json:"ref"`
}

const maxSidePanelRefRunes = 512

// sidePanelNote is the sentence for one open item, "" when there is none or
// its kind or ref is not usable. How to change it is said here because the
// panel follows the item, not a copy: a chart by its card, a file by its name.
func sidePanelNote(item *sidePanelItem) string {
	if item == nil {
		return ""
	}
	ref := strings.TrimSpace(item.Ref)
	if ref == "" || dashboardText(ref, maxSidePanelRefRunes) != ref {
		return ""
	}
	title := dashboardText(item.Title, maxDashboardTitleRunes)
	if title == "" {
		title = "(untitled)"
	}
	switch item.Kind {
	case "email":
		return fmt.Sprintf("the email %q (approval card %s). To change it, stage the whole email again with the same tool", title, ref)
	case "chart":
		return fmt.Sprintf("the card %q (card_id %s). To change it, call show_ui with replaces=%q", title, ref, ref)
	case "file":
		return fmt.Sprintf("the file %q. To change it, save it again under the same path", ref)
	}
	return ""
}

// appendSidePanelBlock notes the open item in the injected context, persisted
// with the user message like every injected block.
func appendSidePanelBlock(injected string, item *sidePanelItem) string {
	note := sidePanelNote(item)
	if note == "" {
		return injected
	}
	return injected + "\n\n[Side panel: beside this chat the user has open " + note +
		"; the panel then shows the new version. \"This\", \"it\" and the like may mean this item. Ignore this note when the message is about something else.]"
}

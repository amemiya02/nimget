package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

// newNotifier returns the notification service, or nil where it cannot
// start: macOS delivers notifications only to bundled apps, so a bare
// binary (go run, the dev build) runs without them.
func newNotifier() *notifications.NotificationService {
	if runtime.GOOS == "darwin" {
		exe, err := os.Executable()
		if err != nil || !strings.Contains(exe, ".app/Contents/MacOS/") {
			return nil
		}
	}
	return notifications.New()
}

// optionalNotifier starts the notification service without letting its
// failure stop the app: Wails aborts when any service fails to start.
type optionalNotifier struct {
	*notifications.NotificationService
	desk   *Desktop
	failed bool
}

func (o *optionalNotifier) ServiceStartup(ctx context.Context, opts application.ServiceOptions) error {
	if err := o.NotificationService.ServiceStartup(ctx, opts); err != nil {
		log.Printf("notifications unavailable: %v", err)
		o.failed = true
		o.desk.notifier.Store(nil)
		return nil
	}
	if isMac {
		o.OnNotificationResponse(o.desk.notificationResponse)
		go o.desk.registerNotificationActions()
	}
	return nil
}

func (o *optionalNotifier) ServiceShutdown() error {
	if o.failed {
		return nil
	}
	return o.NotificationService.ServiceShutdown()
}

// A completed download's macOS notification offers these actions.
const (
	categoryDone = "download-complete"
	actionOpen   = "open"
	actionReveal = "reveal"
)

// registerNotificationActions (re)registers the action buttons in the
// current language.
func (d *Desktop) registerNotificationActions() {
	notifier := d.notifier.Load()
	if notifier == nil {
		return
	}
	err := notifier.RegisterNotificationCategory(notifications.NotificationCategory{
		ID: categoryDone,
		Actions: []notifications.NotificationAction{
			{ID: actionOpen, Title: d.tr("Open")},
			{ID: actionReveal, Title: d.tr("Show in Finder")},
		},
	})
	if err != nil {
		d.log.Warn("register notification actions", "err", err)
	}
}

// notification describes a finished or failed download. On macOS it carries
// the task, so a click can act on it; elsewhere it stays a plain banner.
func (d *Desktop) notification(item download.Item, title string) notifications.NotificationOptions {
	opts := notifications.NotificationOptions{
		ID: item.ID + "-" + string(item.Status), Title: title, Body: filepath.Base(item.Destination),
	}
	if isMac {
		opts.Data = map[string]interface{}{"id": item.ID}
		if item.Status == download.StatusCompleted {
			opts.CategoryID = categoryDone
		}
	}
	return opts
}

// notificationResponse handles a click on a macOS notification: the banner
// itself shows a finished download in Finder, and anything that cannot be
// shown brings up the window instead.
func (d *Desktop) notificationResponse(r notifications.NotificationResult) {
	id, _ := r.Response.UserInfo["id"].(string)
	if r.Error != nil || id == "" {
		return
	}
	// Off the notification centre's callback: opening files can block.
	go func() {
		var err error
		switch {
		case r.Response.ActionIdentifier == actionOpen:
			err = d.Open(id)
		case r.Response.ActionIdentifier == actionReveal,
			r.Response.ActionIdentifier == notifications.DefaultActionIdentifier && r.Response.CategoryID == categoryDone:
			err = d.Reveal(id)
		case r.Response.ActionIdentifier == notifications.DefaultActionIdentifier:
			d.show()
		}
		if err != nil {
			d.show()
		}
	}()
}

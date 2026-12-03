package main

import (
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// eventMenu asks the frontend to open a dialog: "new" or "settings".
const eventMenu = "menu"

const helpURL = "https://github.com/amemiya02/nimget#readme"

func init() {
	application.RegisterEvent[string](eventMenu)
}

var isMac = runtime.GOOS == "darwin"

// newTray adds the tray (menu bar) icon and its menu.
func (d *Desktop) newTray() {
	tray := d.app.SystemTray.New()
	menu := d.app.NewMenu()
	item := func(label string, fn func()) *application.MenuItem {
		mi := menu.Add(d.tr(label)).OnClick(func(*application.Context) { fn() })
		d.tray = append(d.tray, trayItem{item: mi, label: label})
		return mi
	}
	item("Show NimGet", d.show)
	menu.AddSeparator()
	item("Pause all", func() { _ = d.PauseAll() })
	item("Resume all", func() { _ = d.ResumeAll() })
	menu.AddSeparator()
	quit := item("Quit NimGet", d.app.Quit)
	tray.SetMenu(menu)
	if isMac {
		// A menu bar extra is a template image that follows the bar's
		// appearance, and a click opens its menu: no click handler.
		tray.SetTemplateIcon(trayTemplateIcon)
		quit.SetAccelerator("CmdOrCtrl+Q")
		return
	}
	tray.SetIcon(trayIcon)
	tray.SetTooltip("NimGet")
	tray.OnClick(d.show)
}

// appMenu builds the macOS menu bar in the current language. It replaces
// Wails' default, which has reload and developer items, a Help link to
// wails.io, and English labels only.
func (d *Desktop) appMenu() *application.Menu {
	menu := d.app.NewMenu()
	role := func(m *application.Menu, r application.Role, label string) {
		m.AddRole(r)
		if mi := m.FindByRole(r); mi != nil {
			mi.SetLabel(d.tr(label))
		}
	}
	// ask shows the window and has the frontend open one of its dialogs.
	ask := func(m *application.Menu, label, key, what string) {
		m.Add(d.tr(label)).SetAccelerator(key).OnClick(func(*application.Context) {
			d.show()
			d.app.Event.Emit(eventMenu, what)
		})
	}

	app := menu.AddSubmenu("NimGet")
	role(app, application.About, "About NimGet")
	app.AddSeparator()
	ask(app, "Settings…", "CmdOrCtrl+,", "settings")
	app.AddSeparator()
	role(app, application.ServicesMenu, "Services")
	app.AddSeparator()
	role(app, application.Hide, "Hide NimGet")
	role(app, application.HideOthers, "Hide Others")
	role(app, application.UnHide, "Show All")
	app.AddSeparator()
	role(app, application.Quit, "Quit NimGet")

	file := menu.AddSubmenu(d.tr("File"))
	ask(file, "New Download…", "CmdOrCtrl+N", "new")
	file.AddSeparator()
	role(file, application.CloseWindow, "Close Window")

	edit := menu.AddSubmenu(d.tr("Edit"))
	role(edit, application.Undo, "Undo")
	role(edit, application.Redo, "Redo")
	edit.AddSeparator()
	role(edit, application.Cut, "Cut")
	role(edit, application.Copy, "Copy")
	role(edit, application.Paste, "Paste")
	role(edit, application.Delete, "Delete")
	role(edit, application.SelectAll, "Select All")

	window := menu.AddSubmenu(d.tr("Window"))
	role(window, application.Minimise, "Minimize")
	role(window, application.Zoom, "Zoom")
	window.AddSeparator()
	role(window, application.Front, "Bring All to Front")

	help := menu.AddSubmenu(d.tr("Help"))
	help.Add(d.tr("NimGet Help")).OnClick(func(*application.Context) { _ = d.app.Browser.OpenURL(helpURL) })
	return menu
}

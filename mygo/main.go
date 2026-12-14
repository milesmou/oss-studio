package main

import (
	"fmt"
	"log"

	"github.com/egoist/mygo"

	"oss-studio/internal/storage"
)

func main() {
	studio := NewStudio()
	mygo.Bind(studio)

	workspace := storage.NewWorkspaceStore().Load()
	source := themeSourceFor(workspace.ThemeMode)
	mygo.Theme.SetSource(source)

	var mainWin *mygo.Window

	mygo.App.OnSecondInstance(func(_ []string, _ string) {
		if mainWin == nil {
			return
		}
		if mainWin.IsMinimized() {
			mainWin.Unmaximize()
			mainWin.Restore()
		}
		mainWin.Show()
		mainWin.Focus()
	})

	mygo.App.WhenReady(func() {
		if !mygo.App.RequestSingleInstanceLock() {
			mygo.App.Quit()
			return
		}

		dark := source == mygo.ThemeDark || (source == mygo.ThemeSystem && mygo.Theme.IsDark())
		theme := "light"
		bgColor := "#f3f3f8"
		if dark {
			theme = "dark"
			bgColor = "#0f0f15"
		}

		startupScript := fmt.Sprintf(`(() => {
  const applyTheme = () => {
    document.documentElement.dataset.theme = %q;
  };
  if (document.documentElement) {
    applyTheme();
  } else {
    const observer = new MutationObserver(() => {
      if (!document.documentElement) return;
      observer.disconnect();
      applyTheme();
    });
    observer.observe(document, { childList: true });
  }
})();`, theme)

		mainWin = mygo.NewWindow(mygo.WindowOptions{
			Title:           "OSS Studio",
			TitleBarStyle:   mygo.TitleBarHiddenInset,
			TitleBarHeight:  54,
			URL:             "/",
			Width:           1180,
			Height:          760,
			MinWidth:        900,
			MinHeight:       620,
			BackgroundColor: bgColor,
			Page: mygo.PageOptions{
				PreloadScript: startupScript,
			},
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

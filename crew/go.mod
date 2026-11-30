module github.com/noamsto/dispatcher/crew

go 1.26.0

require (
	github.com/alecthomas/kong v1.16.1
	github.com/itchyny/gojq v0.12.19
	github.com/noamsto/hookyard v1.1.0
	github.com/rogpeppe/go-internal v1.15.0
	golang.org/x/sys v0.38.0
)

require (
	github.com/fsnotify/fsnotify v1.10.1 // indirect
	github.com/itchyny/timefmt-go v0.1.8 // indirect
	golang.org/x/tools v0.26.0 // indirect
)

require github.com/noamsto/dispatcher/buswatch v0.0.0

replace github.com/noamsto/dispatcher/buswatch => ../buswatch

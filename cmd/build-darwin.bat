@echo off
pushd "%~dp0"
if not exist "..\dist" mkdir "..\dist"
SET CGO_ENABLED=0
SET GOOS=darwin
SET GOARCH=amd64
go build -mod=vendor -ldflags "-s -w" -o "..\dist\image-transmit-darwin"
SET GOOS=
SET GOARCH=
SET CGO_ENABLED=
popd

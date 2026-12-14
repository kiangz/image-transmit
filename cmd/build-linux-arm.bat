@echo off
pushd "%~dp0"
if not exist "..\dist" mkdir "..\dist"
SET CGO_ENABLED=0
SET GOOS=linux
SET GOARCH=arm64
go build -mod=vendor -ldflags "-s -w" -o "..\dist\image-transmit-arm"
SET GOOS=
SET GOARCH=
SET CGO_ENABLED=
popd

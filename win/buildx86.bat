@echo off
pushd "%~dp0"
if not exist "..\dist" mkdir "..\dist"
rem main.syso is amd64 only, hide it during the 386 build
if exist main.syso ren main.syso main.amd64.bak
if exist rsrc.exe rsrc.exe -manifest main.manifest -ico main.ico -arch 386 -o main.syso
SET GOOS=windows
SET GOARCH=386
go build -mod=vendor -ldflags "-s -w -H windowsgui" -o "..\dist\image-transmit-windows-x86.exe"
SET GOOS=
SET GOARCH=
if exist main.syso del main.syso
if exist main.amd64.bak ren main.amd64.bak main.syso
popd

@echo off
pushd "%~dp0"
if not exist "..\dist" mkdir "..\dist"
go build -mod=vendor -ldflags "-s -w" -o "..\dist\image-transmit-cmd.exe"
popd

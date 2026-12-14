@echo off
pushd "%~dp0"
if not exist "..\dist" mkdir "..\dist"
rem rsrc.exe -manifest main.manifest -o main.syso -ico main.ico
go build -mod=vendor -ldflags "-s -w -H windowsgui" -o "..\dist\image-transmit-windows.exe"
popd

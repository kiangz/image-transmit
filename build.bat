@echo off
REM Build all platforms, outputs go to image-transmit\dist
cd /d "%~dp0"
if not exist dist mkdir dist
pushd win
call build.bat
call buildx86.bat
popd
pushd cmd
call build-win.bat
call build-linux.bat
call build-linux-arm.bat
call build-darwin.bat
popd

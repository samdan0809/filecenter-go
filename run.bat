@echo off
rem filecenter 一键启动（使用同目录下 config.yaml）
cd /d "%~dp0"
filecenter.exe serve -c config.yaml
pause

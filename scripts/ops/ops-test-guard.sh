#!/bin/bash

ops_test_guard() {
    if (exec 3<>/dev/tcp/127.0.0.1/7788) 2>/dev/null; then
        echo "test-guard: 127.0.0.1:7788 有人監聽（像是正式 daemon），拒絕執行這支測試；只能在隔離環境跑" >&2
        exit 3
    fi
    if [ -e "${HOME:-/nonexistent}/.config/agents-manager" ]; then
        echo "test-guard: HOME 底下有正式資料目錄 ~/.config/agents-manager，拒絕執行這支測試；只能在隔離環境（暫存 HOME）跑" >&2
        exit 3
    fi
}

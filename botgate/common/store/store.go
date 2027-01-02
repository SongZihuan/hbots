package store

import "errors"

// ErrSourceNotFound 表示流水线脚本源位置不存在或未配置（例如本地目录路径为空或目录尚未创建）。
// 调用方可据此区分“源不存在”与“源存在但为空”，在热重载时决定保留已有缓存。
var ErrSourceNotFound = errors.New("pipeline source not found")

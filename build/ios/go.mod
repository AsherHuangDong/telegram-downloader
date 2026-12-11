// 这是一个嵌套 Go 模块（nested module），用于把 Wails 模板自带的 iOS 脚手架
// 从根模块的包集合中隔离出去。
//
// 背景：Wails v3 模板把 iOS 相关文件放在 build/ios/ 下（main_ios.go、
// app_options_ios.go、app_options_default.go），它们声明 package main 但不含
// func main —— 因为 iOS 构建并不把它们当作独立包编译，而是通过
// `-overlay build/ios/xcode/overlay.json` 把文件覆盖注入到根包的 main.go 上
// （见 build/ios/Taskfile.yml 的 build 任务）。
//
// 后果：若不加隔离，在 Windows 上执行 `go build ./...` 会把 build/ios 当作一个
// 缺少 main 函数的 main 包，报 "function main is undeclared in the main package"。
//
// 隔离后：
//   - `go build ./...` / `go list ./...` 在根模块下干净通过；
//   - `go run build/ios/scripts/deps/install_deps.go`（iOS 依赖检查脚本）
//     仍使用根模块上下文正常编译运行；
//   - iOS 构建本身不受影响——它用的是 overlay 机制，且始终在 macOS 上执行。
//
// 详见 docs/Phase2-步骤1-桌面运行时验证说明.md 与 build/ios/Taskfile.yml。
module github.com/pczx/telegram-downloader/build/ios

go 1.26.0

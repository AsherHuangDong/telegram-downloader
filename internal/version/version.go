// Package version 保存对外版本号，只在这一处维护。
//
// 用途：只读接口的 ping/描述文件、关于信息、README 与 Release 对齐同一个数字。
package version

// Version 是当前发布版本，与 git tag（v0.2.3）保持一致。
const Version = "0.2.3"

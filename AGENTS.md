项目的文档入口为 docs/01-readme.md
项目的测试应该符合实际，写测试前应该看一下项目内已有的测试用例
修改代码不应删除注释，在修改后应该把注释的说明对齐
TaskRunner handler 必须自行处理可重试错误并只返回延迟时间；handler 返回 Err 表示错误不可重试，Runner 应立即终止该任务
CloudDrive2 的 proto 文件从 <https://www.clouddrive2.com/api/clouddrive.proto> 下载到 proto/clouddrive.proto

项目还在早期阶段,不要被现有的代码影响
不要为了兼容而写补丁代码, 要及时全面的重构
遇到问题和我说, 不要自己干

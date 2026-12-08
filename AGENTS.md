项目的文档入口为 docs/01-readme.md
项目的测试应该符合实际，写测试前应该看一下项目内已有的测试用例
修改代码不应删除注释，在修改后应该把注释的说明对齐
种子流水线（internal/pipeline）以数据库 Torrent.Status 为单一事实来源：单步操作通过 retryDo 仅对 apperrors.IsRetryable 做有限次重试，不可重试或超限后落库 failed（含 failed_stage 与 error_msg）；ctx 取消不标记失败
CloudDrive2 的 proto 文件从 <https://www.clouddrive2.com/api/clouddrive.proto> 下载到 proto/clouddrive.proto

项目还在早期阶段,不要被现有的代码影响
不要为了兼容而写补丁代码, 要及时全面的重构
遇到问题和我说, 不要自己干

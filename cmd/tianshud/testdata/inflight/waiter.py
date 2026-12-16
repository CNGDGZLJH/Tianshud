"""挂死测试的旁观者：一直长轮询收信，请求进行中不算挂死。"""

import tianshu

me = tianshu.connect().self()
for _ in range(6):
    me.recv(timeout_s=5)

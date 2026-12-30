// 远程访问限制共享状态 — 契约权限规则(修订版):回环客户端可写全部设置;
// 非回环客户端仅允许只含 appearance.theme 的补丁,否则 403 forbidden_remote。
// 403 首次发生后置 true,SettingsView 据此禁用除外观外的全部控件并显示说明文字。
import { ref } from 'vue'

export const remoteLimited = ref(false)

/** patch 失败后调用:code 为 forbidden_remote 时标记受限(其余 code 不触发)。 */
export function markRemoteLimited(code: string): void {
  if (code === 'forbidden_remote') remoteLimited.value = true
}
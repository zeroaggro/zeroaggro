import { onBeforeUnmount, ref } from 'vue';

export interface NoticeAction {
  label: string;
  run: () => void;
}

/** A view's own short confirmation ("Key rotated"), with an optional button; it goes away by itself. */
export function useNotice() {
  const notice = ref<{ msg: string; action?: NoticeAction } | null>(null);
  let timer: ReturnType<typeof setTimeout> | undefined;
  function notify(msg: string, action?: NoticeAction) {
    notice.value = { msg, action };
    clearTimeout(timer);
    // One with a button stays long enough to reach it.
    timer = setTimeout(() => (notice.value = null), action ? 8000 : 2800);
  }
  function runNotice() {
    notice.value?.action?.run();
    notice.value = null;
  }
  onBeforeUnmount(() => clearTimeout(timer));
  return { notice, notify, runNotice };
}

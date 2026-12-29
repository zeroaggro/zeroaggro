import { onBeforeUnmount, onMounted } from 'vue';
import { VIEWS, type ViewId, type ViewInfo } from '../router/views';

export type ShortcutAction = { kind: 'view'; view: ViewId } | { kind: 'escape' };

type KeyEventLike = Pick<KeyboardEvent, 'key' | 'ctrlKey' | 'altKey' | 'metaKey' | 'target'>;

function isEditable(target: EventTarget | null): boolean {
  if (!target || typeof (target as Element).closest !== 'function') return false;
  const el = target as HTMLElement;
  if (el.isContentEditable) return true;
  return !!el.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"])');
}

/**
 * Global shortcuts: 1–9 switch to the nth of `views` (the visible ones), Esc closes menus.
 * Ignored with Ctrl/Alt/Meta held, and (except Esc) while typing in form fields.
 */
export function resolveShortcut(e: KeyEventLike, views: readonly ViewInfo[] = VIEWS): ShortcutAction | null {
  if (e.ctrlKey || e.altKey || e.metaKey) return null;
  if (e.key === 'Escape') return { kind: 'escape' };
  if (isEditable(e.target)) return null;
  if (!/^[1-9]$/.test(e.key)) return null;
  const v = views[Number(e.key) - 1];
  return v ? { kind: 'view', view: v.id } : null;
}

export function useGlobalShortcuts(
  handler: (action: ShortcutAction, e: KeyboardEvent) => void,
  views: () => readonly ViewInfo[] = () => VIEWS,
): void {
  const onKey = (e: KeyboardEvent) => {
    if (e.defaultPrevented) return;
    const action = resolveShortcut(e, views());
    if (action) handler(action, e);
  };
  onMounted(() => window.addEventListener('keydown', onKey));
  onBeforeUnmount(() => window.removeEventListener('keydown', onKey));
}

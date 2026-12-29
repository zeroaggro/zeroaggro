import { onBeforeUnmount, onMounted, type Ref } from 'vue';

const FOCUSABLE =
  'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])';

const isEditable = (t: EventTarget | null) => t instanceof Element && !!t.closest('input, textarea, select');

/**
 * Keeps keyboard focus inside a modal dialog while the calling component is mounted. Tab and
 * Shift+Tab wrap around the dialog's controls. Focus that lands outside the dialog, for example
 * from a click on the page behind it, goes back to the dialog element, which needs
 * `tabindex="-1"`. The trap holds even when a request disables the focused control.
 *
 * Escape calls `onEscape`, and the view shortcuts (1–9) are swallowed. The keys are handled on
 * the window in the capture phase, so the app's shortcuts don't run under the dialog. Returning
 * focus to the trigger is the caller's job.
 *
 * `enabled` (default: always) pauses the trap, e.g. for a drawer while a dialog opened on top of
 * it holds focus with its own trap.
 */
export function useModalFocus(dialog: Ref<HTMLElement | null>, onEscape: () => void, enabled: () => boolean = () => true): void {
  function onKeydown(e: KeyboardEvent) {
    if (!enabled()) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      onEscape();
      return;
    }
    if (/^[1-9]$/.test(e.key) && !e.ctrlKey && !e.altKey && !e.metaKey && !isEditable(e.target)) {
      e.preventDefault();
      return;
    }
    if (e.key !== 'Tab') return;
    const items = dialog.value ? Array.from(dialog.value.querySelectorAll<HTMLElement>(FOCUSABLE)) : [];
    if (items.length === 0) {
      e.preventDefault();
      return;
    }
    const first = items[0]!;
    const last = items[items.length - 1]!;
    const active = document.activeElement;
    const inside = active instanceof Node && dialog.value?.contains(active) && active !== dialog.value;
    if (e.shiftKey && (!inside || active === first)) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && (!inside || active === last)) {
      e.preventDefault();
      first.focus();
    }
  }

  function onFocusIn(e: FocusEvent) {
    if (!enabled()) return;
    if (dialog.value && e.target instanceof Node && !dialog.value.contains(e.target)) dialog.value.focus();
  }

  onMounted(() => {
    window.addEventListener('keydown', onKeydown, true);
    document.addEventListener('focusin', onFocusIn);
  });
  onBeforeUnmount(() => {
    window.removeEventListener('keydown', onKeydown, true);
    document.removeEventListener('focusin', onFocusIn);
  });
}

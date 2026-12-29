import { computed, onBeforeUnmount, ref } from 'vue';
import { secondsLeft } from '../domain/login';

/**
 * A Retry-After countdown: `seconds` is the whole seconds left until `retryAt` and ticks once a
 * second only while a wait runs. The timer stops on its own and when the component unmounts.
 */
export function useCountdown(clock: () => number) {
  const retryAt = ref<number | null>(null);
  const now = ref(clock());
  const seconds = computed(() => secondsLeft(retryAt.value, now.value));
  let timer: ReturnType<typeof setInterval> | null = null;

  function stop() {
    if (timer !== null) clearInterval(timer);
    timer = null;
  }
  /** Starts waiting until `at` (epoch ms); null clears the wait. */
  function start(at: number | null) {
    stop();
    retryAt.value = at;
    now.value = clock();
    if (at === null || seconds.value === 0) return;
    timer = setInterval(() => {
      now.value = clock();
      if (seconds.value === 0) stop();
    }, 1000);
  }
  onBeforeUnmount(stop);

  return { seconds, start };
}

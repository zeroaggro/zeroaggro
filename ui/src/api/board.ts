/**
 * The project board (docs/adr/0018-project-board.md): its cards, their values and every change to
 * it. Cloud only: a relay has no such routes, so nothing here may be called on one.
 */
import { encodeSeriesWindow, rfc3339 } from '../domain/analyticsQuery';
import {
  isBoardCard,
  isBoardCardData,
  isBoardOrder,
  isBoardResponse,
  type BoardCard,
  type BoardCardData,
  type BoardKind,
  type BoardLayout,
  type BoardResponse,
  type BoardSeriesInput,
  type BoardSeriesSpec,
  type BoardWindow,
} from './boardWire';
import { endpoints } from './endpoints';
import { checkedBody, createSessionCaller, type HttpClientOptions } from './http';
import type { SeriesWindow } from './types';

export interface BoardCardInput {
  title: string;
  kind: BoardKind;
  layout: BoardLayout;
  window: BoardWindow;
  series: readonly BoardSeriesInput[];
  /** Where to insert it; default: at the end. */
  position?: number;
}
export type BoardCardPatch = Partial<Omit<BoardCardInput, 'position'>>;

export interface BoardPreviewInput {
  kind: Exclude<BoardKind, 'fleet_health'>;
  layout?: BoardLayout;
  series: readonly BoardSeriesInput[];
  /** The card's own window, or the part of time its chart is zoomed to. */
  window: SeriesWindow;
}

export interface BoardClient {
  /** Viewer+: the cards, without their values, and the project's fleet health. */
  getBoard(projectId: string): Promise<BoardResponse>;
  /** Viewer+: a card's values over `window`; without one over the card's own. Outside the plan: 403 plan_limit_exceeded. */
  getCardData(projectId: string, cardId: string, window?: SeriesWindow): Promise<BoardCardData>;
  /** Viewer+: the values of a card that isn't saved. */
  preview(projectId: string, input: BoardPreviewInput): Promise<BoardCardData>;
  /** Editor+. A full board: 409 conflict. */
  createCard(projectId: string, input: BoardCardInput): Promise<BoardCard>;
  /** Editor+: changes only the given fields. */
  updateCard(projectId: string, cardId: string, patch: BoardCardPatch): Promise<BoardCard>;
  /** Editor+. */
  deleteCard(projectId: string, cardId: string): Promise<void>;
  /** Editor+: `cardIds` holds every card of the board once. */
  reorderCards(projectId: string, cardIds: readonly string[]): Promise<BoardCard[]>;
}

/** A series as input: the server refuses its own output fields `unit` and `missing`. */
export function toSeriesInput(s: BoardSeriesInput | BoardSeriesSpec): BoardSeriesInput {
  return {
    source: s.source,
    ...(s.source === 'device' ? { device_id: s.device_id, source_id: s.source_id } : { app_id: s.app_id }),
    metric: s.metric,
    ...(s.agg ? { agg: s.agg } : {}),
    ...(s.label ? { label: s.label } : {}),
  };
}
const withSeries = <T extends { series?: readonly BoardSeriesInput[] }>(input: T) =>
  input.series ? { ...input, series: input.series.map(toSeriesInput) } : input;

function previewBody({ window: w, ...input }: BoardPreviewInput) {
  return { ...withSeries(input), ...(w.range === undefined ? { from: rfc3339(w.from), to: rfc3339(w.to) } : { range: w.range }), ...(w.minTier ? { min_tier: w.minTier } : {}) };
}

export function createBoardClient(options: HttpClientOptions = {}): BoardClient {
  const call = createSessionCaller(options);
  return {
    async getBoard(projectId) {
      const path = endpoints.board(projectId);
      return checkedBody(await call(path), path, isBoardResponse);
    },
    async getCardData(projectId, cardId, window) {
      const path = endpoints.boardCardData(projectId, cardId, window ? encodeSeriesWindow(window) : '');
      return checkedBody(await call(path), path, isBoardCardData);
    },
    async preview(projectId, input) {
      const path = endpoints.boardPreview(projectId);
      return checkedBody(await call(path, { method: 'POST', json: previewBody(input) }), path, isBoardCardData);
    },
    async createCard(projectId, input) {
      const path = endpoints.boardCards(projectId);
      return checkedBody(await call(path, { method: 'POST', json: withSeries(input) }), path, isBoardCard);
    },
    async updateCard(projectId, cardId, patch) {
      const path = endpoints.boardCard(projectId, cardId);
      return checkedBody(await call(path, { method: 'PATCH', json: withSeries(patch) }), path, isBoardCard);
    },
    async deleteCard(projectId, cardId) {
      await call(endpoints.boardCard(projectId, cardId), { method: 'DELETE' });
    },
    async reorderCards(projectId, cardIds) {
      const path = endpoints.boardOrder(projectId);
      return checkedBody(await call(path, { method: 'PUT', json: { card_ids: cardIds } }), path, isBoardOrder).cards;
    },
  };
}

import { change, type Signing } from '@/entities/phone';

export interface Move { ticket: string; to: string; stand: string; fill?: Record<string, string> }
export interface Moved { lane: string; unsent?: string; warning?: string }

// There is no unsigned way to move a ticket, on the computer itself either.
export const moveTicket = (move: Move, signing: Signing) => change<Moved>('move', move, signing);

import { createContext } from 'react';
import type { Schema } from '../api/client';

type RenderManagement = (team: Schema['Membership'], accessError: (error: unknown) => boolean) => React.ReactNode;

export const TeamManagement = createContext<RenderManagement>(() => null);

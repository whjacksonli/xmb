import { z } from 'zod';

import { PortSchema } from '@/schemas/primitives';

export const SocksOutboundSettingsSchema = z.object({
  address: z.string().min(1),
  port: PortSchema,
  user: z.string().optional(),
  pass: z.string().optional(),
});
export type SocksOutboundSettings = z.infer<typeof SocksOutboundSettingsSchema>;

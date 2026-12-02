// Mirror of core/internal/canonical (docs/ADR-003 §1). Must stay byte-identical with Go:
// canonical.test.ts checks the same golden vector as the Go test TestAuthRequestGolden.

export const TAG_AUTH_REQUEST = "KARINA-AUTHREQ-v2"; // v2 adds delivery_address

export class Encoder {
  private parts: Buffer[] = [];
  constructor(tag: string) {
    this.parts.push(Buffer.from(tag + "\x00", "utf8"));
  }
  private u32(n: number): void {
    const b = Buffer.alloc(4);
    b.writeUInt32BE(n);
    this.parts.push(b);
  }
  uuid(tag: number, u: string): this {
    const hex = u.replace(/-/g, "");
    if (!/^[0-9a-fA-F]{32}$/.test(hex)) throw new Error(`invalid uuid ${u}`);
    this.parts.push(Buffer.from([tag]), Buffer.from(hex, "hex"));
    return this;
  }
  int64(tag: number, v: bigint | number): this {
    const b = Buffer.alloc(8);
    b.writeBigInt64BE(BigInt(v));
    this.parts.push(Buffer.from([tag]), b);
    return this;
  }
  string(tag: number, s: string): this {
    const b = Buffer.from(s, "utf8");
    this.parts.push(Buffer.from([tag]));
    this.u32(b.length);
    this.parts.push(b);
    return this;
  }
  raw(tag: number, b: Buffer): this {
    this.parts.push(Buffer.from([tag]));
    this.u32(b.length);
    this.parts.push(b);
    return this;
  }
  bytes(): Buffer {
    return Buffer.concat(this.parts);
  }
}

export const NIL_UUID = "00000000-0000-0000-0000-000000000000";

export interface AuthRequestFields {
  mandate_id: string;
  agent_id: string;
  merchant_id: string;
  category: string;
  amount_idr: number;
  currency: "IDR";
  catalog_item_id?: string;
  request_nonce: Buffer;
  agent_key_id: string;
  delivery_address: string;
}

export function authRequestBytes(r: AuthRequestFields): Buffer {
  return new Encoder(TAG_AUTH_REQUEST)
    .uuid(0x01, r.mandate_id)
    .uuid(0x02, r.agent_id)
    .uuid(0x03, r.merchant_id)
    .string(0x04, r.category)
    .int64(0x05, r.amount_idr)
    .string(0x06, r.currency)
    .uuid(0x07, r.catalog_item_id ?? NIL_UUID)
    .raw(0x08, r.request_nonce)
    .string(0x09, r.agent_key_id)
    .string(0x0a, r.delivery_address)
    .bytes();
}

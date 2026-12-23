import {
  ArrayMinSize,
  IsArray,
  IsBoolean,
  IsIn,
  IsInt,
  IsNotEmpty,
  IsOptional,
  IsString,
  MaxLength,
  Min,
  ValidateNested,
} from 'class-validator';
import { Type } from 'class-transformer';

export class ReturnLineDto {
  @IsString()
  @IsNotEmpty()
  skuId: string;

  @IsOptional()
  @IsString()
  skuName?: string;

  @IsInt()
  @Min(1)
  quantity: number;
}

export const VALID_REASONS = [
  'CHANGED_MIND',
  'WRONG_ITEM',
  'DAMAGED',
  'DEFECTIVE',
  'NOT_AS_DESCRIBED',
  'CHANGE_OF_MIND',
  'SELLER_FAULT',
] as const;

class ReturnRequestFields {
  @IsOptional()
  @IsString()
  @MaxLength(58)
  rmaId?: string;

  @IsOptional()
  @IsInt()
  @Min(1)
  parcelIndex?: number;

  @IsIn(VALID_REASONS)
  reason: string;

  @IsArray()
  @ArrayMinSize(1)
  @ValidateNested({ each: true })
  @Type(() => ReturnLineDto)
  lines: ReturnLineDto[];

  @IsOptional()
  @IsString()
  notes?: string;

  @IsOptional()
  isExchange?: boolean;
}

export class CreateReturnRequestDto extends ReturnRequestFields {
  @IsString()
  @IsNotEmpty()
  orderId: string;
}

export class CreateOrderReturnRequestDto extends ReturnRequestFields {
  @IsOptional()
  @IsString()
  orderId?: string;
}

export class DecisionLineDto {
  @IsString()
  @IsNotEmpty()
  skuId: string;

  @IsInt()
  @Min(0)
  acceptedQuantity: number;
}

export class RefundDecisionDto {
  @IsArray()
  @ArrayMinSize(1)
  @ValidateNested({ each: true })
  @Type(() => DecisionLineDto)
  lines: DecisionLineDto[];

  @IsBoolean()
  sellerFault: boolean;

  @IsOptional()
  @IsString()
  note?: string;
}

export class ExchangeLineDto {
  @IsString()
  @IsNotEmpty()
  skuId: string;

  @IsString()
  @IsNotEmpty()
  replacementSkuId: string;
}

export class ExchangeRequestDto {
  @IsArray()
  @ArrayMinSize(1)
  @ValidateNested({ each: true })
  @Type(() => ExchangeLineDto)
  lines: ExchangeLineDto[];

  @IsBoolean()
  sellerFault: boolean;
}

export class UndeliveredRefundDto {
  @IsString()
  @IsNotEmpty()
  @MaxLength(56)
  shipmentId: string;

  @IsBoolean()
  sellerFault: boolean;
}

// =============================================================================
// Commerce Lab Retail — Khởi tạo Collections, TTL Indexes & Seed Catalog trên MongoDB
// Database: commerce_lab_doc
// =============================================================================

const dbRef = db.getSiblingDB('commerce_lab_doc');

// 1. Catalog Products (B01 — Thông số kỹ thuật đa ngành hàng)
// Index names match the ones catalog-pricing-service creates at start-up; a different name makes it fail with
// IndexOptionsConflict on a fresh database.
dbRef.catalog_products.createIndex({ slug: 1 }, { unique: true, name: 'uniq_slug' });
dbRef.catalog_products.createIndex({ status: 1, primaryCategoryId: 1 });
dbRef.catalog_products.createIndex({ categoryIds: 1 });
dbRef.catalog_sku_specs.createIndex({ productId: 1 }, { name: 'by_product' });

// 2. Order Commercial Snapshots (I04 — Hợp đồng đóng băng lúc mua)
dbRef.order_commercial_snapshots.createIndex({ order_id: 1 }, { unique: true });

// 3. Fulfillment Shipment Timelines (B04 — 30-50 mốc vận đơn dùng $push)
dbRef.fulfillment_timelines.createIndex({ shipment_id: 1 }, { unique: true });
dbRef.fulfillment_timelines.createIndex({ order_id: 1 });

// 4. Support Exception Cases & RMA Dossiers (Mục 17, B06 — Hồ sơ sống & SLA 30p)
dbRef.support_exception_cases.createIndex({ case_id: 1 }, { unique: true });
dbRef.support_exception_cases.createIndex({ status: 1, owner_id: 1, sla_due_at: 1 });

// 5. Payment Raw Webhooks (B03, SC05 — Tự động xóa sau 90 ngày bằng TTL Index)
dbRef.payment_raw_webhooks.createIndex({ received_at: 1 }, { expireAfterSeconds: 7776000 });

// 6. Notification User Inboxes (Notification Service — Tự động xóa sau 90 ngày bằng TTL Index)
dbRef.notify_user_inboxes.createIndex({ recipient_id: 1, is_read: 1, created_at: -1 });
dbRef.notify_user_inboxes.createIndex({ created_at: 1 }, { expireAfterSeconds: 7776000 });

-- Convert write-in names collected by the previous intake version into real
-- merchant groups and attach those staged submissions to the matching group.
INSERT INTO merchant_recipient_groups (merchant_id, title)
SELECT DISTINCT ON (s.merchant_id, lower(btrim(s.reported_group_name)))
       s.merchant_id, btrim(s.reported_group_name)
FROM bulk_intake_submissions s
WHERE s.group_id IS NULL
  AND s.cleaning_status <> 'rejected'
  AND btrim(s.reported_group_name) <> ''
ORDER BY s.merchant_id, lower(btrim(s.reported_group_name)), s.created_at, s.id
ON CONFLICT (merchant_id, lower(btrim(title))) DO NOTHING;

UPDATE bulk_intake_submissions s
SET group_id=g.id, updated_at=now()
FROM merchant_recipient_groups g
WHERE s.group_id IS NULL
  AND s.cleaning_status <> 'rejected'
  AND btrim(s.reported_group_name) <> ''
  AND g.merchant_id=s.merchant_id
  AND lower(btrim(g.title))=lower(btrim(s.reported_group_name));

UPDATE center_users cu
SET group_id=s.group_id
FROM bulk_intake_submissions s
WHERE s.promoted_recipient_id=cu.id
  AND s.cleaning_status='promoted'
  AND s.group_id IS NOT NULL
  AND cu.group_id IS NULL
  AND cu.merchant_id=s.merchant_id;
